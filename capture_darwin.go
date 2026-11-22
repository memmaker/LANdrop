// Screen-sharing capture on macOS: one long-lived ScreenCaptureKit stream of
// the main display. macOS delivers a frame only when something changed, with
// the dirty rectangles attached, so an idle screen costs nothing. Needs the
// Screen Recording permission.
package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework ScreenCaptureKit -framework CoreMedia -framework CoreVideo -framework AppKit -framework CoreGraphics
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <AppKit/AppKit.h>
#include <pthread.h>
#include <stdlib.h>
#include <string.h>

enum { LD_NONE = 0, LD_FRAME = 1, LD_STOPPED = -1 };
#define LD_MAX_RECTS 64

typedef struct {
	pthread_mutex_t mu;
	pthread_cond_t cond;
	CVPixelBufferRef buf; // newest complete frame, retained; NULL once taken
	CGRect rects[LD_MAX_RECTS]; // dirty since the last take, in pixels
	int n, full, fresh, stopped;
	char err[256];
	void *stream, *out; // retained SCStream and LDOut
} ldCap;

@interface LDOut : NSObject <SCStreamOutput, SCStreamDelegate>
@property ldCap *cap;
@end

@implementation LDOut
- (void)stream:(SCStream *)s didOutputSampleBuffer:(CMSampleBufferRef)sb ofType:(SCStreamOutputType)type {
	if (type != SCStreamOutputTypeScreen) return;
	CFArrayRef atts = CMSampleBufferGetSampleAttachmentsArray(sb, false);
	if (!atts || CFArrayGetCount(atts) == 0) return;
	NSDictionary *a = (__bridge NSDictionary *)CFArrayGetValueAtIndex(atts, 0);
	NSNumber *st = a[SCStreamFrameInfoStatus];
	if (st == nil || st.integerValue != SCFrameStatusComplete) return; // idle frames carry no image
	CVPixelBufferRef pb = CMSampleBufferGetImageBuffer(sb);
	if (!pb) return;
	NSArray *dr = a[SCStreamFrameInfoDirtyRects];
	ldCap *c = self.cap;
	pthread_mutex_lock(&c->mu);
	if (c->buf) CVPixelBufferRelease(c->buf);
	c->buf = CVPixelBufferRetain(pb);
	if (dr == nil) c->full = 1;
	for (NSDictionary *d in dr) {
		CGRect r;
		if (c->n < LD_MAX_RECTS && CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)d, &r))
			c->rects[c->n++] = r;
		else
			c->full = 1;
	}
	c->fresh = 1;
	pthread_cond_signal(&c->cond);
	pthread_mutex_unlock(&c->mu);
}
- (void)stream:(SCStream *)s didStopWithError:(NSError *)e {
	ldCap *c = self.cap;
	pthread_mutex_lock(&c->mu);
	c->stopped = 1;
	strlcpy(c->err, e.localizedDescription.UTF8String ?: "capture stopped", sizeof c->err);
	pthread_cond_signal(&c->cond);
	pthread_mutex_unlock(&c->mu);
}
@end

static void ldFail(char *err, NSError *e, const char *fallback) {
	strlcpy(err, e ? e.localizedDescription.UTF8String : fallback, 256);
}

static ldCap *ldStart(int fps, char *err) {
	__block SCShareableContent *content = nil;
	__block NSError *e = nil;
	dispatch_semaphore_t sem = dispatch_semaphore_create(0);
	[SCShareableContent getShareableContentWithCompletionHandler:^(SCShareableContent *sc, NSError *er) {
		content = sc; e = er; dispatch_semaphore_signal(sem);
	}];
	dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
	if (!content) { ldFail(err, e, "no shareable content (Screen Recording permission?)"); return NULL; }
	SCDisplay *disp = nil;
	for (SCDisplay *d in content.displays) if (d.displayID == CGMainDisplayID()) disp = d;
	if (!disp) { ldFail(err, nil, "main display not found"); return NULL; }

	SCStreamConfiguration *cfg = [SCStreamConfiguration new];
	CGDisplayModeRef m = CGDisplayCopyDisplayMode(disp.displayID);
	cfg.width = CGDisplayModeGetPixelWidth(m);
	cfg.height = CGDisplayModeGetPixelHeight(m);
	CGDisplayModeRelease(m);
	cfg.pixelFormat = kCVPixelFormatType_32BGRA;
	cfg.showsCursor = NO; // the cursor travels separately, see ldCursor
	cfg.minimumFrameInterval = CMTimeMake(1, fps);
	cfg.queueDepth = 3;

	ldCap *c = calloc(1, sizeof *c);
	pthread_mutex_init(&c->mu, NULL);
	pthread_cond_init(&c->cond, NULL);
	LDOut *o = [LDOut new];
	o.cap = c;
	SCContentFilter *f = [[SCContentFilter alloc] initWithDisplay:disp excludingWindows:@[]];
	SCStream *s = [[SCStream alloc] initWithFilter:f configuration:cfg delegate:o];
	NSError *ae = nil;
	if (![s addStreamOutput:o type:SCStreamOutputTypeScreen sampleHandlerQueue:dispatch_queue_create("landrop.screen", DISPATCH_QUEUE_SERIAL) error:&ae]) {
		ldFail(err, ae, "addStreamOutput failed");
		free(c);
		return NULL;
	}
	[s startCaptureWithCompletionHandler:^(NSError *er) { e = er; dispatch_semaphore_signal(sem); }];
	dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
	if (e) { ldFail(err, e, ""); free(c); return NULL; }
	c->stream = (__bridge_retained void *)s;
	c->out = (__bridge_retained void *)o;
	return c;
}

// ldNext waits up to ms for a frame. On LD_FRAME the caller owns *buf.
static int ldNext(ldCap *c, int ms, void **buf, CGRect *rects, int *n, int *full) {
	pthread_mutex_lock(&c->mu);
	if (!c->fresh && !c->stopped) {
		struct timespec ts;
		clock_gettime(CLOCK_REALTIME, &ts);
		ts.tv_sec += ms / 1000;
		ts.tv_nsec += (long)(ms % 1000) * 1000000;
		if (ts.tv_nsec >= 1000000000) { ts.tv_sec++; ts.tv_nsec -= 1000000000; }
		pthread_cond_timedwait(&c->cond, &c->mu, &ts);
	}
	int r = c->stopped ? LD_STOPPED : c->fresh ? LD_FRAME : LD_NONE;
	if (r == LD_FRAME) {
		*buf = (void *)c->buf;
		c->buf = NULL;
		memcpy(rects, c->rects, sizeof c->rects);
		*n = c->n;
		*full = c->full;
		c->n = c->full = c->fresh = 0;
	}
	pthread_mutex_unlock(&c->mu);
	return r;
}

// Pixel-buffer access for Go, which cannot pass CVPixelBufferRef cleanly.
typedef struct { unsigned char *base; size_t w, h, pitch; } ldPixels;
static ldPixels ldLock(void *b) {
	CVPixelBufferRef pb = (CVPixelBufferRef)b;
	CVPixelBufferLockBaseAddress(pb, kCVPixelBufferLock_ReadOnly);
	ldPixels p = {CVPixelBufferGetBaseAddress(pb), CVPixelBufferGetWidth(pb), CVPixelBufferGetHeight(pb), CVPixelBufferGetBytesPerRow(pb)};
	return p;
}
static void ldUnlockRelease(void *b) {
	CVPixelBufferRef pb = (CVPixelBufferRef)b;
	CVPixelBufferUnlockBaseAddress(pb, kCVPixelBufferLock_ReadOnly);
	CVPixelBufferRelease(pb);
}

static void ldStop(ldCap *c) {
	SCStream *s = (__bridge_transfer SCStream *)c->stream;
	dispatch_semaphore_t sem = dispatch_semaphore_create(0);
	[s stopCaptureWithCompletionHandler:^(NSError *e) { dispatch_semaphore_signal(sem); }];
	dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC));
	s = nil;
	LDOut *o = (__bridge_transfer LDOut *)c->out;
	o = nil;
	if (c->buf) CVPixelBufferRelease(c->buf);
	pthread_mutex_destroy(&c->mu);
	pthread_cond_destroy(&c->cond);
	free(c);
}

// ldCursor renders the current system cursor at 1x into a malloc'd
// premultiplied RGBA buffer the caller frees. Returns 0 if unavailable.
static int ldCursor(unsigned char **pix, int *w, int *h, int *hx, int *hy) {
	__block unsigned char *out = NULL;
	__block int bw = 0, bh = 0, bx = 0, by = 0;
	dispatch_semaphore_t sem = dispatch_semaphore_create(0);
	void (^grab)(void) = ^{
		@autoreleasepool {
			NSCursor *cur = [NSCursor currentSystemCursor];
			NSSize sz = cur.image.size;
			if (cur && sz.width >= 1 && sz.height >= 1 && sz.width <= 256 && sz.height <= 256) {
				NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithBitmapDataPlanes:NULL
					pixelsWide:(NSInteger)sz.width pixelsHigh:(NSInteger)sz.height bitsPerSample:8 samplesPerPixel:4
					hasAlpha:YES isPlanar:NO colorSpaceName:NSDeviceRGBColorSpace bytesPerRow:(NSInteger)sz.width * 4 bitsPerPixel:32];
				[NSGraphicsContext saveGraphicsState];
				[NSGraphicsContext setCurrentContext:[NSGraphicsContext graphicsContextWithBitmapImageRep:rep]];
				[cur.image drawInRect:NSMakeRect(0, 0, sz.width, sz.height)];
				[NSGraphicsContext restoreGraphicsState];
				bw = (int)sz.width; bh = (int)sz.height;
				bx = (int)cur.hotSpot.x; by = (int)cur.hotSpot.y;
				out = malloc((size_t)bw * bh * 4);
				memcpy(out, rep.bitmapData, (size_t)bw * bh * 4);
			}
		}
		dispatch_semaphore_signal(sem);
	};
	if ([NSThread isMainThread]) grab();
	else dispatch_async(dispatch_get_main_queue(), grab);
	if (dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, NSEC_PER_SEC / 2))) return 0; // main thread busy
	if (!out) return 0;
	*pix = out; *w = bw; *h = bh; *hx = bx; *hy = by;
	return 1;
}
*/
import "C"

import (
	"errors"
	"image"
	"math"
	"time"
	"unsafe"
)

const captureFPS = int(time.Second / frameInterval)

type capturer struct {
	c     *C.ldCap
	frame *image.RGBA // persistent; only dirty areas are rewritten
}

func newCapturer() (*capturer, error) {
	var errb [256]C.char
	c := C.ldStart(C.int(captureFPS), &errb[0])
	if c == nil {
		return nil, errors.New("screen capture: " + C.GoString(&errb[0]))
	}
	return &capturer{c: c}, nil
}

func (cp *capturer) close() { C.ldStop(cp.c) }

// next waits up to wait for a screen change. The returned frame stays valid
// until the next call; dirty == nil means the whole frame changed.
func (cp *capturer) next(wait time.Duration) (*image.RGBA, []image.Rectangle, bool, error) {
	var buf unsafe.Pointer
	var rects [C.LD_MAX_RECTS]C.CGRect
	var n, full C.int
	switch C.ldNext(cp.c, C.int(wait/time.Millisecond), &buf, &rects[0], &n, &full) {
	case C.LD_NONE:
		return nil, nil, false, nil
	case C.LD_STOPPED:
		return nil, nil, false, errors.New("screen capture stopped: " + C.GoString(&cp.c.err[0]))
	}
	px := C.ldLock(buf)
	defer C.ldUnlockRelease(buf)
	w, h, pitch := int(px.w), int(px.h), int(px.pitch)
	src := unsafe.Slice((*byte)(px.base), pitch*h)
	var dirty []image.Rectangle
	if cp.frame == nil || cp.frame.Rect.Dx() != w || cp.frame.Rect.Dy() != h {
		cp.frame = image.NewRGBA(image.Rect(0, 0, w, h))
		full = 1
	}
	if full == 0 {
		dirty = make([]image.Rectangle, 0, n) // non-nil: an empty list means nothing changed
		for _, r := range rects[:n] {
			dirty = append(dirty, image.Rect(
				int(math.Floor(float64(r.origin.x))), int(math.Floor(float64(r.origin.y))),
				int(math.Ceil(float64(r.origin.x+r.size.width))), int(math.Ceil(float64(r.origin.y+r.size.height)))))
		}
	}
	if dirty == nil {
		copyBGRA(cp.frame, src, pitch, cp.frame.Rect)
	}
	for _, r := range dirty {
		copyBGRA(cp.frame, src, pitch, r)
	}
	return cp.frame, dirty, true, nil
}

func (cp *capturer) cursor() (cursorShape, bool) {
	var pix *C.uchar
	var w, h, hx, hy C.int
	if C.ldCursor(&pix, &w, &h, &hx, &hy) == 0 {
		return cursorShape{}, false
	}
	defer C.free(unsafe.Pointer(pix))
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	copy(img.Pix, unsafe.Slice((*byte)(unsafe.Pointer(pix)), len(img.Pix)))
	return cursorShape{img, image.Pt(int(hx), int(hy))}, true
}
