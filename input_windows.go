// Keyboard input on Windows via SendInput (user32). Pure syscall, no cgo; works
// on Windows 7+. The INPUT layout here is amd64-only, matching the build targets.
package main

import (
	"fmt"
	"strings"
	"unsafe"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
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

func sendInput(a inputArgs) error {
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
	switch e.Kind {
	case evMove:
		return sendAll([]input{mouseIn(x, y, 0, mouseMove|mouseAbsolute)})
	case evDown, evUp:
		f, ok := winButtonFlags[e.Button]
		if !ok {
			return fmt.Errorf("unknown mouse button %d", e.Button)
		}
		bf := f[0]
		if e.Kind == evUp {
			bf = f[1]
		}
		return sendAll([]input{mouseIn(x, y, 0, mouseMove|mouseAbsolute|bf)})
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
		vk, ok := winKeyVK[e.Key]
		if !ok {
			return fmt.Errorf("unmapped key %q", e.Key)
		}
		var flags uint32
		if winExtended[e.Key] {
			flags |= keyeventfExtended
		}
		if e.Kind == evKeyUp {
			flags |= keyeventfKeyup
		}
		return sendAll([]input{kbInput(vk, 0, flags)})
	}
	return fmt.Errorf("unknown event %q", e.Kind)
}

// winExtended keys need KEYEVENTF_EXTENDEDKEY or Windows reads them as numpad keys.
var winExtended = map[fyne.KeyName]bool{
	fyne.KeyLeft: true, fyne.KeyRight: true, fyne.KeyUp: true, fyne.KeyDown: true,
	fyne.KeyHome: true, fyne.KeyEnd: true, fyne.KeyPageUp: true, fyne.KeyPageDown: true,
	fyne.KeyInsert: true, fyne.KeyDelete: true, desktop.KeyControlRight: true, desktop.KeyAltRight: true,
	desktop.KeySuperLeft: true, desktop.KeySuperRight: true,
}

var winKeyVK = func() map[fyne.KeyName]uint16 {
	m := map[fyne.KeyName]uint16{
		fyne.KeyReturn: 0x0D, fyne.KeyEnter: 0x0D, fyne.KeyTab: 0x09, fyne.KeyBackspace: 0x08,
		fyne.KeyEscape: 0x1B, fyne.KeySpace: 0x20, fyne.KeyDelete: 0x2E, fyne.KeyInsert: 0x2D,
		fyne.KeyHome: 0x24, fyne.KeyEnd: 0x23, fyne.KeyPageUp: 0x21, fyne.KeyPageDown: 0x22,
		fyne.KeyLeft: 0x25, fyne.KeyUp: 0x26, fyne.KeyRight: 0x27, fyne.KeyDown: 0x28,
		fyne.KeySemicolon: 0xBA, fyne.KeyEqual: 0xBB, fyne.KeyComma: 0xBC, fyne.KeyMinus: 0xBD,
		fyne.KeyPeriod: 0xBE, fyne.KeySlash: 0xBF, fyne.KeyBackTick: 0xC0, fyne.KeyLeftBracket: 0xDB,
		fyne.KeyBackslash: 0xDC, fyne.KeyRightBracket: 0xDD, fyne.KeyApostrophe: 0xDE,
		desktop.KeyShiftLeft: 0xA0, desktop.KeyShiftRight: 0xA1, desktop.KeyControlLeft: 0xA2,
		desktop.KeyControlRight: 0xA3, desktop.KeyAltLeft: 0xA4, desktop.KeyAltRight: 0xA5,
		desktop.KeySuperLeft: 0x5B, desktop.KeySuperRight: 0x5C, desktop.KeyMenu: 0x5D,
		desktop.KeyCapsLock: 0x14, desktop.KeyPrintScreen: 0x2C,
	}
	for c := 'A'; c <= 'Z'; c++ { // VK codes equal ASCII for letters and digits
		m[fyne.KeyName(string(c))] = uint16(c)
	}
	for c := '0'; c <= '9'; c++ {
		m[fyne.KeyName(string(c))] = uint16(c)
	}
	for i := 1; i <= 12; i++ {
		m[fyne.KeyName(fmt.Sprintf("F%d", i))] = uint16(0x6F + i)
	}
	return m
}()
