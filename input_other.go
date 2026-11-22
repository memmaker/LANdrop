//go:build !darwin && !windows

package main

import "fmt"

func sendInput(inputArgs) error {
	return fmt.Errorf("remote input is not supported on this platform")
}

func inputPermission() error { return nil }

type injector struct{}

func (injector) inject(remoteEvent) error {
	return fmt.Errorf("remote input is not supported on this platform")
}

func localToPC(int) (pcScan, bool) { return 0, false }
