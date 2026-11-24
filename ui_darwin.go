// macOS side of agent UI automation: window capture through ScreenCaptureKit,
// raising windows through Accessibility, desktop coordinates.
package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework ScreenCaptureKit -framework AppKit -framework ApplicationServices -framework CoreGraphics
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#include <stdlib.h>
#include <string.h>

extern AXError _AXUIElementGetWindow(AXUIElementRef, CGWindowID *); // private, stable since 10.5

// ldRaise unminimizes and raises window wid of pid and activates its app.
// Returns 1 if the window was found through Accessibility.
static int ldRaise(pid_t pid, uint32_t wid) {
	NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
	if (!app) return -1;
	[app unhide];
	int found = 0;
	AXUIElementRef ax = AXUIElementCreateApplication(pid);
	CFArrayRef wins = NULL;
	if (AXUIElementCopyAttributeValue(ax, kAXWindowsAttribute, (CFTypeRef *)&wins) == kAXErrorSuccess && wins) {
		for (CFIndex i = 0; i < CFArrayGetCount(wins); i++) {
			AXUIElementRef w = (AXUIElementRef)CFArrayGetValueAtIndex(wins, i);
			CGWindowID id = 0;
			if (_AXUIElementGetWindow(w, &id) != kAXErrorSuccess || id != wid) continue;
			AXUIElementSetAttributeValue(w, kAXMinimizedAttribute, kCFBooleanFalse);
			AXUIElementSetAttributeValue(w, kAXMainAttribute, kCFBooleanTrue);
			AXUIElementPerformAction(w, kAXRaiseAction);
			found = 1;
		}
		CFRelease(wins);
	}
	CFRelease(ax);
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
	[app activateWithOptions:NSApplicationActivateIgnoringOtherApps];
#pragma clang diagnostic pop
	return found;
}

static void ldHide(pid_t pid) { [[NSRunningApplication runningApplicationWithProcessIdentifier:pid] hide]; }

// ldCapWin renders window wid alone at w x h into *pix (RGBA, malloc'd).
static int ldCapWin(uint32_t wid, int w, int h, unsigned char **pix, char *err, int errn) {
	if (@available(macOS 14.0, *)) {
		__block SCWindow *win = nil;
		__block NSError *e = nil;
		dispatch_semaphore_t sem = dispatch_semaphore_create(0);
		[SCShareableContent getShareableContentExcludingDesktopWindows:NO onScreenWindowsOnly:NO completionHandler:^(SCShareableContent *c, NSError *er) {
			for (SCWindow *x in c.windows) if (x.windowID == wid) win = x;
			e = er;
			dispatch_semaphore_signal(sem);
		}];
		dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC));
		if (!win) {
			snprintf(err, errn, "%s", e ? e.localizedDescription.UTF8String : "window not shareable (Screen Recording permission?)");
			return -1;
		}
		SCContentFilter *f = [[SCContentFilter alloc] initWithDesktopIndependentWindow:win];
		SCStreamConfiguration *cfg = [SCStreamConfiguration new];
		cfg.width = w;
		cfg.height = h;
		cfg.showsCursor = NO;
		cfg.ignoreShadowsSingleWindow = YES;
		__block CGImageRef img = NULL;
		[SCScreenshotManager captureImageWithFilter:f configuration:cfg completionHandler:^(CGImageRef im, NSError *er) {
			if (im) img = CGImageRetain(im);
			e = er;
			dispatch_semaphore_signal(sem);
		}];
		dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC));
		if (!img) {
			snprintf(err, errn, "%s", e ? e.localizedDescription.UTF8String : "no image");
			return -1;
		}
		*pix = calloc((size_t)w * h, 4);
		CGColorSpaceRef cs = CGColorSpaceCreateDeviceRGB();
		CGContextRef ctx = CGBitmapContextCreate(*pix, w, h, 8, (size_t)w * 4, cs, (CGBitmapInfo)kCGImageAlphaPremultipliedLast);
		CGContextDrawImage(ctx, CGRectMake(0, 0, w, h), img);
		CGContextRelease(ctx);
		CGColorSpaceRelease(cs);
		CGImageRelease(img);
		return 0;
	}
	snprintf(err, errn, "window capture needs macOS 14");
	return -1;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"os"
	"unsafe"

	"github.com/kbinani/screenshot"
)

// captureWindow renders w alone, at its size in points.
func captureWindow(w windowInfo) (*image.RGBA, error) {
	var pix *C.uchar
	var msg [256]C.char
	if C.ldCapWin(C.uint32_t(w.ID), C.int(w.W), C.int(w.H), &pix, &msg[0], C.int(len(msg))) != 0 {
		return nil, errors.New(C.GoString(&msg[0]))
	}
	defer C.free(unsafe.Pointer(pix))
	img := image.NewRGBA(image.Rect(0, 0, w.W, w.H))
	copy(img.Pix, unsafe.Slice((*byte)(unsafe.Pointer(pix)), len(img.Pix)))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff // windows have no meaningful transparency here
	}
	return img, nil
}

// deskFraction maps a screen point to the fractions of the main display that
// the CGEvent injector scales by; points beyond it reach the other displays.
func deskFraction(p image.Point) (float64, float64) {
	b := screenshot.GetDisplayBounds(0)
	return float64(p.X-b.Min.X) / float64(b.Dx()), float64(p.Y-b.Min.Y) / float64(b.Dy())
}

func raiseWindow(w windowInfo) (string, error) {
	switch C.ldRaise(C.pid_t(w.PID), C.uint32_t(w.ID)) {
	case -1:
		return "", fmt.Errorf("process %d is gone", w.PID)
	case 0:
		return "activate app (window not reachable through Accessibility)", nil
	}
	return "Accessibility raise", nil
}

// minimizeWindow hides w's whole app: macOS has no per-window minimize
// without Accessibility on each window, and hiding is what gets it out of the way.
func minimizeWindow(w windowInfo) error {
	C.ldHide(C.pid_t(w.PID))
	return nil
}

func selfElevated() bool { return os.Geteuid() == 0 }

// vkKey: macOS keys are physical key codes either way.
func vkKey(name string, down bool) error {
	sc, ok := keyScan[name]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	k := evKeyUp
	if down {
		k = evKeyDown
	}
	return agentInput.inject(remoteEvent{Kind: k, Scan: sc})
}

var errNoBackground = errors.New("background input is Windows only")

func postKey(windowID, string, pcScan, bool) error           { return errNoBackground }
func postChar(windowID, rune) error                           { return errNoBackground }
func postMouse(windowID, image.Point, remoteEvent) error      { return errNoBackground }
