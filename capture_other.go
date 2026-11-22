//go:build !darwin && !windows

package main

import (
	"errors"
	"image"
	"time"
)

type capturer struct{}

func newCapturer() (*capturer, error) {
	return nil, errors.New("screen sharing is supported on macOS and Windows only")
}
func (*capturer) close() {}
func (*capturer) next(time.Duration) (*image.RGBA, []image.Rectangle, bool, error) {
	return nil, nil, false, errors.New("unsupported")
}
func (*capturer) cursor() (cursorShape, bool) { return cursorShape{}, false }
