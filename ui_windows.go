// Windows side of agent UI automation: virtual keys, background (posted)
// input, desktop coordinates, focus and elevation.
package main

import (
	"fmt"
	"image"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procPostMessageW        = user32.NewProc("PostMessageW")
	procScreenToClient      = user32.NewProc("ScreenToClient")
	procMapVirtualKeyW      = user32.NewProc("MapVirtualKeyW")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procBringWindowToTop    = user32.NewProc("BringWindowToTop")
	procAttachThreadInput   = user32.NewProc("AttachThreadInput")
	procGetDpiForWindow     = user32.NewProc("GetDpiForWindow")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	mouseVirtualDesk  = 0x4000
	swRestore         = 9
	swMinimize        = 6
	vkMenu            = 0x12
	wmKeyDown         = 0x100
	wmKeyUp           = 0x101
	wmChar            = 0x102
	wmSysKeyDown      = 0x104
	wmSysKeyUp        = 0x105
	wmMouseMove       = 0x200
	wmMouseWheel      = 0x20A
	wmMouseHWheel     = 0x20E
	wheelDelta        = 120
	dpiDefault        = 96
)

func metric(i int) int {
	v, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int(int32(v))
}

// deskFraction maps a screen point to 0..1 of the virtual desktop, which
// absolute input with MOUSEEVENTF_VIRTUALDESK takes.
func deskFraction(p image.Point) (float64, float64) {
	x, y, w, h := metric(smXVirtualScreen), metric(smYVirtualScreen), metric(smCXVirtualScreen), metric(smCYVirtualScreen)
	return float64(p.X-x) / float64(max(w-1, 1)), float64(p.Y-y) / float64(max(h-1, 1))
}

// vkOf is the virtual-key code for a key name.
func vkOf(name string) (uint16, error) {
	if vk, ok := winVK[name]; ok {
		return vk, nil
	}
	if vk, ok := winMods[name]; ok {
		return vk, nil
	}
	extra := map[string]uint16{
		"insert": 0x2D, "capslock": 0x14, "rshift": 0xA1, "rctrl": 0xA3, "ralt": 0xA5,
		"numenter": 0x0D, "num*": 0x6A, "num+": 0x6B, "num-": 0x6D, "num.": 0x6E, "num/": 0x6F,
	}
	if vk, ok := extra[name]; ok {
		return vk, nil
	}
	if n, ok := strings.CutPrefix(name, "num"); ok && len(n) == 1 && n[0] >= '0' && n[0] <= '9' {
		return 0x60 + uint16(n[0]-'0'), nil
	}
	if n, ok := strings.CutPrefix(name, "f"); ok {
		if i, err := strconv.Atoi(n); err == nil && i >= 1 && i <= 24 {
			return 0x70 + uint16(i-1), nil
		}
	}
	if len([]rune(name)) == 1 {
		r, _, _ := procVkKeyScan.Call(uintptr(uint16([]rune(name)[0])))
		if int16(r) != -1 {
			return uint16(r) & 0xFF, nil
		}
	}
	return 0, fmt.Errorf("unknown key %q", name)
}

// vkKey sends one virtual-key event, with its scan code so games that read
// the scan code from the message still see the right key.
func vkKey(name string, down bool) error {
	vk, err := vkOf(name)
	if err != nil {
		return err
	}
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	var flags uint32
	if keyScan[name]&pcExtended != 0 {
		flags |= keyeventfExtended
	}
	if !down {
		flags |= keyeventfKeyup
	}
	return sendAll([]input{kbInput(vk, uint16(scan), flags)})
}

func post(id windowID, msg uint32, wp, lp uintptr) error {
	if r, _, err := procPostMessageW.Call(uintptr(id), uintptr(msg), wp, lp); r == 0 {
		return fmt.Errorf("PostMessage to window %d: %v", id, err)
	}
	return nil
}

// postKey posts a key message as a real keystroke would produce it; the
// window's own message loop turns it into WM_CHAR.
func postKey(id windowID, name string, sc pcScan, down bool) error {
	vk, err := vkOf(name)
	if err != nil {
		return err
	}
	if sc == 0 {
		s, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
		sc = pcScan(s)
	}
	lp := uintptr(1) | uintptr(sc&0xFF)<<16
	if sc&pcExtended != 0 {
		lp |= 1 << 24
	}
	msg := uint32(wmKeyDown)
	if !down {
		msg, lp = wmKeyUp, lp|1<<30|1<<31
	}
	if vk == vkMenu {
		msg += wmSysKeyDown - wmKeyDown
	}
	return post(id, msg, uintptr(vk), lp)
}

func postChar(id windowID, r rune) error { return post(id, wmChar, uintptr(r), 1) }

// winMouseMsg: the down and up message and wParam flag per button.
var winMouseMsg = map[mouseButton][3]uint32{
	btnLeft: {0x201, 0x202, 0x1}, btnRight: {0x204, 0x205, 0x2}, btnMiddle: {0x207, 0x208, 0x10},
}

func postMouse(id windowID, p image.Point, e remoteEvent) error {
	if e.Kind == evScroll {
		lp := uintptr(uint16(int16(p.X))) | uintptr(uint16(int16(p.Y)))<<16 // wheel messages take screen coordinates
		if e.DY != 0 {
			if err := post(id, wmMouseWheel, uintptr(uint16(int16(e.DY*wheelPerFyneUnit)))<<16, lp); err != nil {
				return err
			}
		}
		if e.DX != 0 {
			return post(id, wmMouseHWheel, uintptr(uint16(int16(-e.DX*wheelPerFyneUnit)))<<16, lp)
		}
		return nil
	}
	pt := struct{ X, Y int32 }{int32(p.X), int32(p.Y)}
	procScreenToClient.Call(uintptr(id), uintptr(unsafe.Pointer(&pt)))
	lp := uintptr(uint16(int16(pt.X))) | uintptr(uint16(int16(pt.Y)))<<16
	m, ok := winMouseMsg[e.Button]
	if !ok {
		return fmt.Errorf("unknown mouse button %d", e.Button)
	}
	switch e.Kind {
	case evMove:
		return post(id, wmMouseMove, 0, lp)
	case evDown:
		return post(id, m[0], uintptr(m[2]), lp)
	case evUp:
		return post(id, m[1], 0, lp)
	}
	return fmt.Errorf("unknown event %q", e.Kind)
}

func selfElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// processElevated reports whether pid runs elevated; nil if its token is not
// readable, which for a non-elevated LANdrop usually means it is.
func processElevated(pid uint32) *bool {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(p)
	var t windows.Token
	if windows.OpenProcessToken(p, windows.TOKEN_QUERY, &t) != nil {
		return nil
	}
	defer t.Close()
	e := t.IsElevated()
	return &e
}

func windowScale(h windows.HWND) float64 {
	if procGetDpiForWindow.Find() != nil { // before Windows 10 1607
		return 1
	}
	dpi, _, _ := procGetDpiForWindow.Call(uintptr(h))
	if dpi == 0 {
		return 1
	}
	return float64(dpi) / dpiDefault
}

// raiseWindow restores, raises and focuses w. Windows lets only the
// foreground process hand over focus, so after a plain SetForegroundWindow it
// borrows the foreground thread's input state, then taps Alt (which counts
// as user input and lifts the lock).
func raiseWindow(w windowInfo) (string, error) {
	h := uintptr(w.ID)
	if w.State == winMinimized {
		procShowWindow.Call(h, swRestore)
	}
	fg := func() bool { return windows.GetForegroundWindow() == windows.HWND(h) }
	procSetForegroundWindow.Call(h)
	if fg() {
		return "SetForegroundWindow", nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fgTid, _ := windows.GetWindowThreadProcessId(windows.GetForegroundWindow(), nil)
	me := windows.GetCurrentThreadId()
	if fgTid != 0 && fgTid != me {
		procAttachThreadInput.Call(uintptr(me), uintptr(fgTid), 1)
		procBringWindowToTop.Call(h)
		procSetForegroundWindow.Call(h)
		procAttachThreadInput.Call(uintptr(me), uintptr(fgTid), 0)
	}
	if fg() {
		return "AttachThreadInput", nil
	}
	sendAll([]input{kbInput(vkMenu, 0, 0), kbInput(vkMenu, 0, keyeventfKeyup)})
	procSetForegroundWindow.Call(h)
	time.Sleep(50 * time.Millisecond)
	if fg() {
		return "Alt tap", nil
	}
	return "", fmt.Errorf("Windows refused to bring window %d to the foreground", w.ID)
}

func minimizeWindow(w windowInfo) error {
	procShowWindow.Call(uintptr(w.ID), swMinimize)
	return nil
}
