package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Vision -framework Foundation -framework CoreGraphics
#import <Vision/Vision.h>
#include <stdlib.h>
#include <string.h>

// ldOCR recognises the text in a w×h RGBA image and returns JSON
// {lines: [{text, words: [{text, x, y, w, h}]}]} or {error}, in image pixels
// from the top-left, as a malloc'd string.
static char *ldOCR(const void *rgba, int w, int h) {
	@autoreleasepool {
		CGColorSpaceRef cs = CGColorSpaceCreateDeviceRGB();
		CGContextRef ctx = CGBitmapContextCreate((void *)rgba, w, h, 8, (size_t)w * 4, cs, (CGBitmapInfo)kCGImageAlphaPremultipliedLast);
		CGImageRef img = CGBitmapContextCreateImage(ctx);
		CGContextRelease(ctx);
		CGColorSpaceRelease(cs);
		VNRecognizeTextRequest *req = [[VNRecognizeTextRequest alloc] init];
		req.recognitionLevel = VNRequestTextRecognitionLevelAccurate;
		req.usesLanguageCorrection = NO;
		NSError *err = nil;
		VNImageRequestHandler *hd = [[VNImageRequestHandler alloc] initWithCGImage:img options:@{}];
		BOOL ok = [hd performRequests:@[req] error:&err];
		CGImageRelease(img);
		NSDictionary *out;
		if (!ok) {
			out = @{@"error": err.localizedDescription ?: @"recognition failed"};
		} else {
			NSMutableArray *lines = [NSMutableArray array];
			for (VNRecognizedTextObservation *o in req.results) {
				VNRecognizedText *t = [o topCandidates:1].firstObject;
				if (!t) continue;
				NSMutableArray *words = [NSMutableArray array];
				[t.string enumerateSubstringsInRange:NSMakeRange(0, t.string.length) options:NSStringEnumerationByWords
					usingBlock:^(NSString *word, NSRange r, NSRange er, BOOL *stop) {
					VNRectangleObservation *b = [t boundingBoxForRange:r error:nil];
					if (!b) return;
					CGRect n = b.boundingBox; // normalised, origin bottom-left
					[words addObject:@{@"text": word, @"x": @(n.origin.x * w), @"y": @((1 - n.origin.y - n.size.height) * h),
						@"w": @(n.size.width * w), @"h": @(n.size.height * h)}];
				}];
				[lines addObject:@{@"text": t.string, @"words": words}];
			}
			out = @{@"lines": lines};
		}
		NSData *json = [NSJSONSerialization dataWithJSONObject:out options:0 error:nil];
		char *s = malloc(json.length + 1);
		memcpy(s, json.bytes, json.length);
		s[json.length] = 0;
		return s;
	}
}
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"image"
	"unsafe"
)

// ocrImage recognises the text in img with Vision.
func ocrImage(img *image.RGBA) ([]rawLine, error) {
	b := img.Bounds()
	if img.Stride != 4*b.Dx() {
		img = cropRGBA(img, b)
	}
	s := C.ldOCR(unsafe.Pointer(&img.Pix[0]), C.int(b.Dx()), C.int(b.Dy()))
	defer C.free(unsafe.Pointer(s))
	var res struct {
		Lines []rawLine
		Error string
	}
	if err := json.Unmarshal([]byte(C.GoString(s)), &res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, fmt.Errorf("OCR: %s", res.Error)
	}
	return res.Lines, nil
}
