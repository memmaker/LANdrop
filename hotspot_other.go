//go:build !darwin && !windows

package main

import "fmt"

var errNoHotspot = fmt.Errorf("hotspot mode is not supported on this platform")

var platform = hotspotOS{
	creds: func() (hotspotCreds, error) { return hotspotCreds{}, errNoHotspot },
	start: func(hotspotCreds) error { return errNoHotspot },
	stop:  func() error { return errNoHotspot },
	join:  func(hotspotCreds) error { return errNoHotspot },
}
