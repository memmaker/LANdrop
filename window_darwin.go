// Window list on macOS via CGWindowList. Titles need the Screen Recording
// permission; without it they come back empty.
package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework CoreGraphics -framework CoreFoundation -framework AppKit
#include <CoreGraphics/CoreGraphics.h>
#import <AppKit/AppKit.h>
#include <string.h>

typedef struct {
	uint32_t id;
	int32_t pid;
	int onscreen;
	double x, y, w, h;
	char app[256];
	char title[512];
} ldWin;

static void ldStr(CFDictionaryRef d, CFStringRef k, char *out, int n) {
	CFStringRef s = CFDictionaryGetValue(d, k);
	if (s) CFStringGetCString(s, out, n, kCFStringEncodingUTF8);
}

// ldScale is the backing scale of the display showing most of r.
static double ldScale(CGRect r) {
	CGDirectDisplayID d;
	uint32_t n = 0;
	if (CGGetDisplaysWithRect(r, 1, &d, &n) != kCGErrorSuccess || n == 0) d = CGMainDisplayID();
	CGDisplayModeRef m = CGDisplayCopyDisplayMode(d);
	double pts = CGDisplayBounds(d).size.width, s = m && pts > 0 ? CGDisplayModeGetPixelWidth(m) / pts : 1;
	if (m) CGDisplayModeRelease(m);
	return s;
}

static int32_t ldFrontPID(void) {
	@autoreleasepool { return NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier; }
}

// ldWindows fills out with normal (layer 0) windows, front to back.
static int ldWindows(ldWin *out, int max) {
	CFArrayRef a = CGWindowListCopyWindowInfo(kCGWindowListOptionAll | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
	if (!a) return -1;
	int k = 0;
	for (CFIndex i = 0; i < CFArrayGetCount(a) && k < max; i++) {
		CFDictionaryRef d = CFArrayGetValueAtIndex(a, i);
		int layer = -1;
		CFNumberRef n = CFDictionaryGetValue(d, kCGWindowLayer);
		if (!n || !CFNumberGetValue(n, kCFNumberIntType, &layer) || layer != 0) continue;
		ldWin *w = &out[k];
		memset(w, 0, sizeof *w);
		CFNumberGetValue(CFDictionaryGetValue(d, kCGWindowNumber), kCFNumberSInt32Type, &w->id);
		CFNumberGetValue(CFDictionaryGetValue(d, kCGWindowOwnerPID), kCFNumberSInt32Type, &w->pid);
		CFBooleanRef on = CFDictionaryGetValue(d, kCGWindowIsOnscreen);
		w->onscreen = on && CFBooleanGetValue(on);
		CGRect r;
		if (CGRectMakeWithDictionaryRepresentation(CFDictionaryGetValue(d, kCGWindowBounds), &r)) {
			w->x = r.origin.x; w->y = r.origin.y; w->w = r.size.width; w->h = r.size.height;
		}
		ldStr(d, kCGWindowOwnerName, w->app, sizeof w->app);
		ldStr(d, kCGWindowName, w->title, sizeof w->title);
		k++;
	}
	CFRelease(a);
	return k;
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

// maxWindows bounds one listing; a desktop has a few hundred at most.
const maxWindows = 2048

func listWindows() ([]windowInfo, error) {
	buf := make([]C.ldWin, maxWindows)
	n := int(C.ldWindows(&buf[0], C.int(len(buf))))
	if n < 0 {
		return nil, errors.New("CGWindowListCopyWindowInfo failed")
	}
	out := make([]windowInfo, 0, n)
	front, focused := int(C.ldFrontPID()), false
	for _, w := range buf[:n] {
		wi := windowInfo{
			ID: windowID(w.id), PID: int(w.pid),
			Title: C.GoString((*C.char)(unsafe.Pointer(&w.title[0]))),
			App:   C.GoString((*C.char)(unsafe.Pointer(&w.app[0]))),
			X:     int(w.x), Y: int(w.y), W: int(w.w), H: int(w.h),
			State: winOffscreen,
			Scale: float64(C.ldScale(C.CGRectMake(w.x, w.y, w.w, w.h))),
		}
		if w.onscreen != 0 {
			wi.State = winVisible
			// the frontmost app's first window; the list runs front to back
			wi.Focused = !focused && wi.PID == front
			focused = focused || wi.Focused
		}
		out = append(out, wi)
	}
	return out, nil
}
