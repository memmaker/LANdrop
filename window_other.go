//go:build !darwin && !windows

package main

import (
	"errors"
	"image"
)

func listWindows() ([]windowInfo, error) {
	return nil, errors.New("windows are supported on macOS and Windows only")
}

var errNoUI = errors.New("UI automation is supported on macOS and Windows only")

func captureWindow(windowInfo) (*image.RGBA, error)      { return nil, errNoUI }
func deskFraction(image.Point) (float64, float64)        { return 0, 0 }
func raiseWindow(windowInfo) (string, error)             { return "", errNoUI }
func minimizeWindow(windowInfo) error                    { return errNoUI }
func selfElevated() bool                                 { return false }
func vkKey(string, bool) error                           { return errNoUI }
func postKey(windowID, string, pcScan, bool) error       { return errNoUI }
func postChar(windowID, rune) error                      { return errNoUI }
func postMouse(windowID, image.Point, remoteEvent) error { return errNoUI }

func ocrImage(*image.RGBA) ([]rawLine, error) { return nil, errNoUI }
