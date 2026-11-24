//go:build !darwin && !windows

package main

import "errors"

func listWindows() ([]windowInfo, error) {
	return nil, errors.New("windows are supported on macOS and Windows only")
}
