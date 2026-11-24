// Keyboard input on Windows via SendInput (user32). Pure syscall, no cgo; works
// on Windows 7+. The INPUT layout here is amd64-only, matching the build targets.
package main

import (
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32        = windows.NewLazySystemDLL("user32.dll")
	procSendInput = user32.NewProc("SendInput")
	procVkKeyScan = user32.NewProc("VkKeyScanW")
)

const (
	inputKeyboard    = 1
	keyeventfKeyup   = 0x0002
	keyeventfUnicode = 0x0004
)

// input mirrors the Win32 INPUT struct for the keyboard case on amd64 (40 bytes):
// Type + padding, then a 32-byte union large enough for KEYBDINPUT/MOUSEINPUT.
type input struct {
	Type uint32
	_    uint32
	Data [32]byte
}

func kbInput(vk, scan uint16, flags uint32) input {
	var in input
	in.Type = inputKeyboard
	p := unsafe.Pointer(&in.Data[0])
	*(*uint16)(p) = vk                                 // wVk
	*(*uint16)(unsafe.Pointer(uintptr(p) + 2)) = scan  // wScan
	*(*uint32)(unsafe.Pointer(uintptr(p) + 4)) = flags // dwFlags
	return in
}

func sendAll(in []input) error {
	if len(in) == 0 {
		return nil
	}
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		return fmt.Errorf("SendInput sent %d of %d events: %v", n, len(in), err)
	}
	return nil
}

var winVK = map[string]uint16{
	"enter": 0x0D, "return": 0x0D, "tab": 0x09, "space": 0x20,
	"backspace": 0x08, "delete": 0x2E, "escape": 0x1B, "esc": 0x1B,
	"left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
}

var winMods = map[string]uint16{
	"ctrl": 0x11, "control": 0x11, "alt": 0x12, "option": 0x12,
	"shift": 0x10, "cmd": 0x5B, "command": 0x5B, "win": 0x5B,
}

func sendInput(a inputStep) error {
	if a.Text == "" && a.Key == "" {
		return fmt.Errorf("nothing to send")
	}
	if a.Text != "" {
		var ev []input
		for _, r := range a.Text { // type each rune as a Unicode event (BMP)
			ev = append(ev,
				kbInput(0, uint16(r), keyeventfUnicode),
				kbInput(0, uint16(r), keyeventfUnicode|keyeventfKeyup))
		}
		if err := sendAll(ev); err != nil {
			return err
		}
	}
	if a.Key != "" {
		return pressChord(a.Key)
	}
	return nil
}

func pressChord(chord string) error {
	parts := strings.Split(chord, "+")
	key := strings.TrimSpace(parts[len(parts)-1])
	var mods []uint16
	for _, m := range parts[:len(parts)-1] {
		vk, ok := winMods[strings.ToLower(strings.TrimSpace(m))]
		if !ok {
			return fmt.Errorf("unknown modifier %q", m)
		}
		mods = append(mods, vk)
	}
	vk, ok := winVK[strings.ToLower(key)]
	if !ok {
		if len([]rune(key)) != 1 {
			return fmt.Errorf("unknown key %q", key)
		}
		r, _, _ := procVkKeyScan.Call(uintptr(uint16([]rune(key)[0])))
		vk = uint16(r) & 0xFF // low byte is the virtual-key code
	}
	var ev []input
	for _, m := range mods {
		ev = append(ev, kbInput(m, 0, 0))
	}
	ev = append(ev, kbInput(vk, 0, 0), kbInput(vk, 0, keyeventfKeyup))
	for i := len(mods) - 1; i >= 0; i-- {
		ev = append(ev, kbInput(mods[i], 0, keyeventfKeyup))
	}
	return sendAll(ev)
}

// ---- screen-sharing input: mouse and physical keys via SendInput ----

const (
	inputMouse         = 0
	mouseMove          = 0x0001
	mouseWheel         = 0x0800
	mouseHWheel        = 0x1000
	mouseAbsolute      = 0x8000
	keyeventfExtended  = 0x0001
	keyeventfScancode  = 0x0008
	wheelPerFyneUnit   = 12 // Fyne reports ~10 units per notch, Windows wants 120
	absoluteCoordRange = 65535
)

func inputPermission() error { return nil }

// mouseIn builds a MOUSEINPUT: dx, dy, mouseData, dwFlags at the union start.
func mouseIn(dx, dy int32, data int32, flags uint32) input {
	var in input
	in.Type = inputMouse
	p := unsafe.Pointer(&in.Data[0])
	*(*int32)(p) = dx
	*(*int32)(unsafe.Pointer(uintptr(p) + 4)) = dy
	*(*int32)(unsafe.Pointer(uintptr(p) + 8)) = data
	*(*uint32)(unsafe.Pointer(uintptr(p) + 12)) = flags
	return in
}

var winButtonFlags = map[mouseButton][2]uint32{ // down, up
	btnLeft: {0x0002, 0x0004}, btnRight: {0x0008, 0x0010}, btnMiddle: {0x0020, 0x0040},
}

type injector struct{}

// ponytail: absolute coords cover the primary monitor, which is what shareDisplay captures.
func (injector) inject(e remoteEvent) error {
	x, y := int32(e.X*absoluteCoordRange), int32(e.Y*absoluteCoordRange)
	abs := uint32(mouseMove | mouseAbsolute)
	if e.desk {
		abs |= mouseVirtualDesk
	}
	switch e.Kind {
	case evMove:
		return sendAll([]input{mouseIn(x, y, 0, abs)})
	case evDown, evUp:
		f, ok := winButtonFlags[e.Button]
		if !ok {
			return fmt.Errorf("unknown mouse button %d", e.Button)
		}
		bf := f[0]
		if e.Kind == evUp {
			bf = f[1]
		}
		return sendAll([]input{mouseIn(x, y, 0, abs|bf)})
	case evScroll:
		var ev []input
		if e.DY != 0 {
			ev = append(ev, mouseIn(0, 0, int32(e.DY*wheelPerFyneUnit), mouseWheel))
		}
		if e.DX != 0 {
			ev = append(ev, mouseIn(0, 0, int32(-e.DX*wheelPerFyneUnit), mouseHWheel))
		}
		return sendAll(ev)
	case evKeyDown, evKeyUp:
		if e.Scan == 0 {
			return fmt.Errorf("key without scancode")
		}
		flags := uint32(keyeventfScancode)
		if e.Scan&pcExtended != 0 {
			flags |= keyeventfExtended
		}
		if e.Kind == evKeyUp {
			flags |= keyeventfKeyup
		}
		return sendAll([]input{kbInput(0, uint16(e.Scan&0xFF), flags)})
	}
	return fmt.Errorf("unknown event %q", e.Kind)
}

// localToPC: GLFW on Windows reports the set-1 scancode, extended keys with 0x100.
func localToPC(sc int) (pcScan, bool) { return pcScan(sc), sc > 0 && sc <= 0x1FF }
