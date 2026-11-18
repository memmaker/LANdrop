// Hotspot on Windows: Mobile Hotspot (WinRT NetworkOperatorTetheringManager),
// driven through Windows PowerShell 5.1, which can call WinRT directly. The
// hotspot shares the current internet connection and uses the SSID and key
// already configured in Windows Settings; nothing is overwritten.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unicode/utf16"
)

var platform = hotspotOS{canHost: true, start: startHotspot, stop: stopHotspot, join: joinHotspotOS}

// tetherScript starts or stops tethering ($env:LANDROP_TETHER) and prints the
// access point's credentials as JSON.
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
  if ($env:LANDROP_TETHER -eq 'start') { $op = $mgr.StartTetheringAsync() } else { $op = $mgr.StopTetheringAsync() }
  $task = $asTask.MakeGenericMethod($resultType).Invoke($null, @($op))
  $task.Wait(-1) | Out-Null
  if ("$($task.Result.Status)" -ne 'Success') { throw "$($task.Result.Status) $($task.Result.AdditionalErrorMessage)" }
  $cfg = $mgr.GetCurrentAccessPointConfiguration()
  @{ssid = $cfg.Ssid; key = $cfg.Passphrase} | ConvertTo-Json -Compress
} catch { [Console]::Error.WriteLine($_); exit 1 }
`

func tether(action string) (hotspotCreds, error) {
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
		return hotspotCreds{}, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var c hotspotCreds
	if err := json.Unmarshal(bytes.TrimSpace(out), &c); err != nil {
		return hotspotCreds{}, fmt.Errorf("unexpected tethering output %q: %w", out, err)
	}
	return c, nil
}

func startHotspot() (hotspotCreds, error) { return tether("start") }

func stopHotspot() error { _, err := tether("stop"); return err }

// ponytail: Windows cannot join a hotspot yet; add a netsh wlan profile+connect
// here once there is a second Windows machine to test against.
func joinHotspotOS(hotspotCreds) error {
	return fmt.Errorf("joining a hotspot is not supported on Windows yet")
}
