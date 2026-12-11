// Hotspot on Windows: Mobile Hotspot (WinRT NetworkOperatorTetheringManager),
// driven through Windows PowerShell 5.1, which can call WinRT directly. The
// hotspot shares the current internet connection and uses the SSID and key
// already configured in Windows Settings; nothing is overwritten.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// hasWifi: Mobile Hotspot needs a Wi-Fi adapter; without one Windows cannot
// even create its tethering manager (ERROR_NOT_FOUND).
// ponytail: checked at startup; a Wi-Fi stick plugged in later counts after a restart.
var hasWifi = len(adaptersOfType(windows.IF_TYPE_IEEE80211)) > 0

var platform = hotspotOS{
	canHost: hasWifi,
	creds:   func() (hotspotCreds, error) { t, err := tether("config"); return t.hotspotCreds, err },
	start:   func(hotspotCreds) error { _, err := tether("start"); return err },
	stop:    func() error { _, err := tether("stop"); return err },
	hosting: func() (bool, error) {
		if !hasWifi {
			return false, nil
		}
		t, err := tether("config")
		return t.On, err
	},
	join:      joinHotspotOS,
	forget:    forgetHotspotOS,
	linkLocal: func(string) bool { return true },
	wired:     func() map[string]bool { return adaptersOfType(windows.IF_TYPE_ETHERNET_CSMACD) },
}

// adaptersOfType names the adapters of one IfType (Ethernet, Wi-Fi), by the
// friendly name net.Interface uses on Windows.
func adaptersOfType(ifType uint32) map[string]bool {
	out := map[string]bool{}
	size := uint32(16 << 10)
	for {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			appendLog("adapter list error: " + err.Error())
			return out
		}
		for a := first; a != nil; a = a.Next {
			if a.IfType == ifType {
				out[windows.UTF16PtrToString(a.FriendlyName)] = true
			}
		}
		return out
	}
}

// tetherScript starts or stops tethering, or does neither ("config"), as
// $env:LANDROP_TETHER says, and prints the access point's credentials and
// whether it is on as JSON.
const tetherScript = `
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [Text.Encoding]::UTF8
try {
  Add-Type -AssemblyName System.Runtime.WindowsRuntime
  $asTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object { $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation` + "`" + `1' } | Select-Object -First 1
  $resultType = [Windows.Networking.NetworkOperators.NetworkOperatorTetheringOperationResult,Windows.Networking.NetworkOperators,ContentType=WindowsRuntime]
  $conn = [Windows.Networking.Connectivity.NetworkInformation,Windows.Networking.Connectivity,ContentType=WindowsRuntime]::GetInternetConnectionProfile()
  if ($null -eq $conn) { throw 'no internet connection to share' }
  $mgr = [Windows.Networking.NetworkOperators.NetworkOperatorTetheringManager,Windows.Networking.NetworkOperators,ContentType=WindowsRuntime]::CreateFromConnectionProfile($conn)
  if ($env:LANDROP_TETHER -ne 'config') {
    if ($env:LANDROP_TETHER -eq 'start') { $op = $mgr.StartTetheringAsync() } else { $op = $mgr.StopTetheringAsync() }
    $task = $asTask.MakeGenericMethod($resultType).Invoke($null, @($op))
    $task.Wait(-1) | Out-Null
    if ("$($task.Result.Status)" -ne 'Success') { throw "$($task.Result.Status) $($task.Result.AdditionalErrorMessage)" }
  }
  $cfg = $mgr.GetCurrentAccessPointConfiguration()
  @{ssid = $cfg.Ssid; key = $cfg.Passphrase; on = ("$($mgr.TetheringOperationalState)" -eq 'On')} | ConvertTo-Json -Compress
} catch { [Console]::Error.WriteLine($_); exit 1 }
`

// tethering is Windows Mobile Hotspot's state.
type tethering struct {
	hotspotCreds
	On bool `json:"on"`
}

func tether(action string) (tethering, error) {
	u := utf16.Encode([]rune(tetherScript))
	raw := make([]byte, 0, 2*len(u))
	for _, c := range u {
		raw = append(raw, byte(c), byte(c>>8))
	}
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw))
	cmd.Env = append(cmd.Environ(), "LANDROP_TETHER="+action)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return tethering{}, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var c tethering
	if err := json.Unmarshal(bytes.TrimSpace(out), &c); err != nil {
		return tethering{}, fmt.Errorf("unexpected tethering output %q: %w", out, err)
	}
	return c, nil
}

// wlanProfile is a one-off profile for a hotspot: WPA2 with a passphrase;
// manual, so Windows never joins it by itself; and nonBroadcast, so Windows
// probes for it instead of waiting for its next scan to list it.
const wlanProfile = `<?xml version="1.0"?>
<WLANProfile xmlns="http://www.microsoft.com/networking/WLAN/profile/v1">
  <name>%[1]s</name>
  <SSIDConfig><SSID><name>%[1]s</name></SSID><nonBroadcast>true</nonBroadcast></SSIDConfig>
  <connectionType>ESS</connectionType>
  <connectionMode>manual</connectionMode>
  <MSM><security>
    <authEncryption><authentication>WPA2PSK</authentication><encryption>AES</encryption><useOneX>false</useOneX></authEncryption>
    <sharedKey><keyType>passPhrase</keyType><protected>false</protected><keyMaterial>%[2]s</keyMaterial></sharedKey>
  </security></MSM>
</WLANProfile>
`

// joinHotspotOS connects Wi-Fi to the hotspot through a temporary profile.
// "netsh wlan connect" only submits the request, so the caller confirms by
// finding the host on the new network. When the hotspot goes away, Windows
// returns to its own auto-connect network.
func joinHotspotOS(c hotspotCreds) error {
	var ssid, key bytes.Buffer
	xml.EscapeText(&ssid, []byte(c.SSID))
	xml.EscapeText(&key, []byte(c.Key))
	f, err := os.CreateTemp("", "landrop-wlan-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintf(f, wlanProfile, ssid.String(), key.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	for _, args := range [][]string{
		{"wlan", "add", "profile", "filename=" + f.Name(), "user=current"},
		{"wlan", "connect", "name=" + c.SSID},
	} {
		if err := netsh(args...); err != nil {
			return err
		}
	}
	return nil
}

// forgetHotspotOS removes the hotspot's profile again.
func forgetHotspotOS(c hotspotCreds) error {
	return netsh("wlan", "delete", "profile", "name="+c.SSID)
}

func netsh(args ...string) error {
	cmd := exec.Command("netsh", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("netsh %s: %w: %s", strings.Join(args[:3], " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
