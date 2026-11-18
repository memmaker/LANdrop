// Hotspot on macOS: client only. macOS has no Wi-Fi Direct and no API to create
// a network, so a Mac can join a peer's hotspot but never host one.
package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework CoreWLAN -framework Foundation
#import <CoreWLAN/CoreWLAN.h>
#include <stdlib.h>
#include <string.h>

// Name of the default Wi-Fi interface (e.g. "en0"), or NULL. Caller frees.
static char *wifiDevice(void) {
	@autoreleasepool {
		NSString *n = [[[CWWiFiClient sharedWiFiClient] interface] interfaceName];
		return n ? strdup([n UTF8String]) : NULL;
	}
}
*/
import "C"

import (
	"fmt"
	"os/exec"
	"strings"
	"unsafe"
)

var platform = hotspotOS{
	canHost: false,
	start:   func() (hotspotCreds, error) { return hotspotCreds{}, fmt.Errorf("macOS cannot host a hotspot") },
	stop:    func() error { return fmt.Errorf("macOS cannot host a hotspot") },
	join:    joinHotspotOS,
}

// joinHotspotOS switches Wi-Fi to the hotspot. networksetup exits 0 even when
// the join fails, so the caller confirms by finding the host on the new network.
// ponytail: the hotspot stays in the Mac's known networks afterwards; remove it
// with CoreWLAN's configuration API if that ever gets in the way.
func joinHotspotOS(c hotspotCreds) error {
	name := C.wifiDevice()
	if name == nil {
		return fmt.Errorf("no Wi-Fi interface")
	}
	defer C.free(unsafe.Pointer(name))
	out, err := exec.Command("networksetup", "-setairportnetwork", C.GoString(name), c.SSID, c.Key).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		appendLog("networksetup: " + msg)
	}
	return nil
}
