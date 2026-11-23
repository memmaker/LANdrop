// Hotspot on macOS.
//
// Client: join a peer's hotspot with networksetup.
//
// Host: the access point behind Internet Sharing, started through CoreWiFi, a
// private framework (no public API creates a Wi-Fi network). It needs no admin
// rights, but while it runs macOS takes the Wi-Fi client link down, so the Mac
// is off the router's network and has no internet unless it is wired. The
// access point hands out no IPv4 addresses; peers talk IPv6 link-local on it.
// Verified on macOS 26.5 (Apple Silicon), see HOTSPOT.md.
package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework CoreWLAN -framework Foundation -framework SystemConfiguration
#import <CoreWLAN/CoreWLAN.h>
#import <SystemConfiguration/SystemConfiguration.h>
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

// ethernetDevices returns the BSD names of the Ethernet interfaces (built-in,
// USB and Thunderbolt adapters), one per line; the caller frees it.
static char *ethernetDevices(void) {
	NSMutableString *out = [NSMutableString string];
	NSArray *all = CFBridgingRelease(SCNetworkInterfaceCopyAll());
	for (id i in all) {
		SCNetworkInterfaceRef ifc = (__bridge SCNetworkInterfaceRef)i;
		NSString *bsd = (__bridge NSString *)SCNetworkInterfaceGetBSDName(ifc);
		if (bsd && CFEqual(SCNetworkInterfaceGetInterfaceType(ifc), kSCNetworkInterfaceTypeEthernet)) {
			[out appendFormat:@"%@\n", bsd];
		}
	}
	return strdup(out.UTF8String);
}

// The parts of CoreWiFi's CWFInterface and CWFHostAPConfiguration used here.
@interface NSObject (LANdropCoreWiFi)
- (void)activate;
- (id)channel;
- (BOOL)startHostAPModeWithConfiguration:(id)config error:(NSError **)error;
- (void)stopHostAPMode;
- (void)setSSID:(NSData *)ssid;
- (void)setSecurityType:(unsigned long)type;
- (void)setChannel:(id)channel;
- (void)setPassword:(NSString *)password;
@end

// CoreWiFi's security type for WPA2 Personal (found by probing: Windows sees
// the access point as WPA2-Personal/CCMP).
static const unsigned long cwfSecurityWPA2Personal = 16;

// Name of the default Wi-Fi interface (e.g. "en0"), or NULL. Caller frees.
static char *wifiDevice(void) {
	@autoreleasepool {
		NSString *n = [[[CWWiFiClient sharedWiFiClient] interface] interfaceName];
		return n ? strdup([n UTF8String]) : NULL;
	}
}

// The CoreWiFi interface object, or nil if this macOS does not have it.
static id coreWiFi(void) {
	static id iface;
	static dispatch_once_t once;
	dispatch_once(&once, ^{
		dlopen("/System/Library/PrivateFrameworks/CoreWiFi.framework/CoreWiFi", RTLD_NOW);
		iface = [[NSClassFromString(@"CWFInterface") alloc] init];
		[iface activate];
	});
	return iface;
}

// Starts the access point on the channel Wi-Fi is currently using. Returns NULL
// on success, else an error message the caller frees.
static char *apStart(const char *ssid, const char *key) {
	@autoreleasepool {
		@try {
			id wifi = coreWiFi();
			id config = [[NSClassFromString(@"CWFHostAPConfiguration") alloc] init];
			if (!wifi || !config) return strdup("this macOS has no access point API (CoreWiFi)");
			id channel = nil;
			for (int i = 0; i < 20 && !(channel = [wifi channel]); i++) usleep(100000); // just activated
			if (!channel) return strdup("Wi-Fi has no current channel; connect it to a network first");
			[config setSSID:[NSData dataWithBytes:ssid length:strlen(ssid)]];
			[config setSecurityType:cwfSecurityWPA2Personal];
			[config setChannel:channel];
			[config setPassword:[NSString stringWithUTF8String:key]];
			NSError *error = nil;
			if (![wifi startHostAPModeWithConfiguration:config error:&error])
				return strdup(error ? [[error description] UTF8String] : "the access point did not start");
			return NULL;
		} @catch (NSException *e) {
			return strdup([[e reason] UTF8String]);
		}
	}
}

// Stops the access point. Returns NULL on success, else an error message.
static char *apStop(void) {
	@autoreleasepool {
		@try {
			[coreWiFi() stopHostAPMode];
			return NULL;
		} @catch (NSException *e) {
			return strdup([[e reason] UTF8String]);
		}
	}
}
*/
import "C"

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unsafe"
)

var platform = hotspotOS{
	canHost:      true,
	leavesRouter: true,
	creds:        newHotspotCreds,
	start:        startHotspot,
	stop:         stopHotspot,
	join:         joinHotspotOS,
	linkLocal:    func(name string) bool { return name == wifiDevice() || name == apInterface() },
	wired:        ethernetDevices,
}

func ethernetDevices() map[string]bool {
	c := C.ethernetDevices()
	defer C.free(unsafe.Pointer(c))
	out := map[string]bool{}
	for _, name := range strings.Fields(C.GoString(c)) {
		out[name] = true
	}
	return out
}

// How long the access point's interface may take to come up, and Wi-Fi to be
// back on its own network after the access point stopped.
const (
	apUpTimeout     = 10 * time.Second
	wifiBackTimeout = 30 * time.Second
)

var (
	apMu    sync.Mutex
	apIface string // the access point's interface while hosting (e.g. "ap1")
)

func apInterface() string { apMu.Lock(); defer apMu.Unlock(); return apIface }

var wifiDevice = sync.OnceValue(func() string {
	name := C.wifiDevice()
	if name == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(name))
	return C.GoString(name)
})

// cError turns an error message from C (NULL = none) into an error and frees it.
func cError(msg *C.char) error {
	if msg == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(msg))
	return errors.New(C.GoString(msg))
}

// newHotspotCreds makes up a network name and key for one hotspot session.
func newHotspotCreds() (hotspotCreds, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return hotspotCreds{}, err
	}
	return hotspotCreds{SSID: "LANdrop-" + hex.EncodeToString(b[:2]), Key: hex.EncodeToString(b[2:])}, nil
}

// linkLocalIfaces names the interfaces that are up with an IPv6 link-local address.
func linkLocalIfaces() map[string]bool {
	out := map[string]bool{}
	ifs, _ := net.Interfaces()
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() == nil && n.IP.IsLinkLocalUnicast() {
				out[ifi.Name] = true
			}
		}
	}
	return out
}

func hasIPv4(ifname string) bool {
	ifi, err := net.InterfaceByName(ifname)
	if err != nil {
		return false
	}
	addrs, _ := ifi.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
			return true
		}
	}
	return false
}

// startHotspot turns the access point on and finds the interface it runs on:
// the one that comes up because of it.
func startHotspot(c hotspotCreds) error {
	before := linkLocalIfaces()
	ssid, key := C.CString(c.SSID), C.CString(c.Key)
	defer C.free(unsafe.Pointer(ssid))
	defer C.free(unsafe.Pointer(key))
	if err := cError(C.apStart(ssid, key)); err != nil {
		return err
	}
	for deadline := time.Now().Add(apUpTimeout); ; time.Sleep(200 * time.Millisecond) {
		for name := range linkLocalIfaces() {
			if !before[name] {
				apMu.Lock()
				apIface = name
				apMu.Unlock()
				return nil
			}
		}
		if time.Now().After(deadline) {
			stopErr := cError(C.apStop())
			return errors.Join(fmt.Errorf("the access point's interface did not come up"), stopErr)
		}
	}
}

// stopHotspot turns the access point off and waits for Wi-Fi to be back on its
// own network. macOS does not always re-join by itself; switching Wi-Fi off and
// on makes it.
func stopHotspot() error {
	apMu.Lock()
	apIface = ""
	apMu.Unlock()
	if err := cError(C.apStop()); err != nil {
		return err
	}
	dev := wifiDevice()
	back := func() bool {
		for deadline := time.Now().Add(wifiBackTimeout); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
			if hasIPv4(dev) {
				return true
			}
		}
		return false
	}
	if back() {
		return nil
	}
	appendLog("Wi-Fi did not re-join its network, switching it off and on")
	for _, state := range []string{"off", "on"} {
		if out, err := exec.Command("networksetup", "-setairportpower", dev, state).CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if !back() {
		return fmt.Errorf("Wi-Fi is not back on its network")
	}
	return nil
}

// joinHotspotOS switches Wi-Fi to the hotspot. networksetup exits 0 even when
// the join fails, so the caller confirms by finding the host on the new network.
// ponytail: the hotspot stays in the Mac's known networks afterwards; remove it
// with CoreWiFi's known-network API if that ever gets in the way.
func joinHotspotOS(c hotspotCreds) error {
	dev := wifiDevice()
	if dev == "" {
		return fmt.Errorf("no Wi-Fi interface")
	}
	out, err := exec.Command("networksetup", "-setairportnetwork", dev, c.SSID, c.Key).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		appendLog("networksetup: " + msg)
	}
	return nil
}
