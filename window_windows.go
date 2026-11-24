// Window list on Windows via EnumWindows. Bounds are the visible frame (DWM
// extended frame bounds) in physical pixels, matching screenshots as long as
// the process is DPI aware (the GUI's GLFW makes it so).
package main

import (
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procGetWindowTextW       = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW = user32.NewProc("GetWindowTextLengthW")
	procIsIconic             = user32.NewProc("IsIconic")
	procIsZoomed             = user32.NewProc("IsZoomed")
	procGetWindowRect        = user32.NewProc("GetWindowRect")
	procDwmGetWindowAttr     = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
)

const (
	dwmwaExtendedFrameBounds = 9
	dwmwaCloaked             = 14 // UWP windows on other virtual desktops, suspended apps
)

type winRect struct{ Left, Top, Right, Bottom int32 }

func listWindows() ([]windowInfo, error) {
	fg := windows.GetForegroundWindow()
	var out []windowInfo
	elevated := map[uint32]*bool{}
	cb := syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		if !windows.IsWindowVisible(h) {
			return 1
		}
		var cloaked uint32
		if r, _, _ := procDwmGetWindowAttr.Call(uintptr(h), dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4); r == 0 && cloaked != 0 {
			return 1
		}
		n, _, _ := procGetWindowTextLengthW.Call(uintptr(h))
		if n == 0 {
			return 1 // untitled helper windows
		}
		title := make([]uint16, n+1)
		procGetWindowTextW.Call(uintptr(h), uintptr(unsafe.Pointer(&title[0])), n+1)
		var r winRect
		if hr, _, _ := procDwmGetWindowAttr.Call(uintptr(h), dwmwaExtendedFrameBounds, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r)); hr != 0 {
			procGetWindowRect.Call(uintptr(h), uintptr(unsafe.Pointer(&r)))
		}
		w := windowInfo{
			ID: windowID(h), Title: windows.UTF16ToString(title), Focused: h == fg,
			X: int(r.Left), Y: int(r.Top), W: int(r.Right - r.Left), H: int(r.Bottom - r.Top),
			State: winVisible,
		}
		if v, _, _ := procIsIconic.Call(uintptr(h)); v != 0 {
			w.State = winMinimized
		} else if v, _, _ := procIsZoomed.Call(uintptr(h)); v != 0 {
			w.State = winMaximized
		}
		var pid uint32
		windows.GetWindowThreadProcessId(h, &pid)
		w.PID, w.App, w.Scale = int(pid), processName(pid), windowScale(h)
		e, ok := elevated[pid]
		if !ok {
			e = processElevated(pid)
			elevated[pid] = e
		}
		w.Elevated = e
		out = append(out, w)
		return 1
	})
	if err := windows.EnumWindows(cb, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// processName is the executable's base name, or "" if the process is not readable.
func processName(pid uint32) string {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	buf := make([]uint16, windows.MAX_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(p, 0, &buf[0], &n) != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}
