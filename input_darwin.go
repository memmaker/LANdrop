// Keyboard input on macOS via System Events (osascript). Needs the Accessibility
// permission for LANdrop, or the events are silently dropped.
package main

/*
#cgo LDFLAGS: -framework ApplicationServices -framework Carbon
#include <ApplicationServices/ApplicationServices.h>
#include <Carbon/Carbon.h>
static bool ldISOKeyboard(void) { return KBGetLayoutType(LMGetKbdType()) == kKeyboardISO; }

static CGPoint ldPoint(double nx, double ny) {
	CGRect b = CGDisplayBounds(CGMainDisplayID());
	return CGPointMake(b.origin.x + nx * b.size.width, b.origin.y + ny * b.size.height);
}
static void ldMouse(CGEventType t, double nx, double ny, CGMouseButton btn, int clicks) {
	CGEventRef e = CGEventCreateMouseEvent(NULL, t, ldPoint(nx, ny), btn);
	if (clicks > 0) CGEventSetIntegerValueField(e, kCGMouseEventClickState, clicks);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static void ldScroll(int dx, int dy) {
	CGEventRef e = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, dy, dx);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static void ldKey(CGKeyCode k, bool down, CGEventFlags f) {
	CGEventRef e = CGEventCreateKeyboardEvent(NULL, k, down);
	CGEventSetFlags(e, f);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static int ldTrusted(void) {
	const void *k[] = {kAXTrustedCheckOptionPrompt};
	const void *v[] = {kCFBooleanTrue};
	CFDictionaryRef d = CFDictionaryCreate(NULL, k, v, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	int r = AXIsProcessTrustedWithOptions(d);
	CFRelease(d);
	return r;
}
*/
import "C"

import (
	"fmt"
	"maps"
	"os/exec"
	"strings"
	"sync"
	"time"
)

func sendInput(a inputArgs) error {
	if a.Text == "" && a.Key == "" {
		return fmt.Errorf("nothing to send")
	}
	if a.Text != "" {
		if err := osa("keystroke " + aqs(a.Text)); err != nil {
			return err
		}
	}
	if a.Key != "" {
		return osaKey(a.Key)
	}
	return nil
}

var macKeyCode = map[string]int{
	"enter": 36, "return": 36, "tab": 48, "space": 49,
	"backspace": 51, "delete": 51, "escape": 53, "esc": 53,
	"left": 123, "right": 124, "down": 125, "up": 126,
	"home": 115, "end": 119, "pageup": 116, "pagedown": 121,
}

var macMods = map[string]string{
	"cmd": "command down", "command": "command down",
	"ctrl": "control down", "control": "control down",
	"alt": "option down", "option": "option down",
	"shift": "shift down",
}

// osaKey presses one key or chord like "enter" or "cmd+shift+4".
func osaKey(chord string) error {
	parts := strings.Split(chord, "+")
	key := strings.TrimSpace(parts[len(parts)-1])
	var mods []string
	for _, m := range parts[:len(parts)-1] {
		v, ok := macMods[strings.ToLower(strings.TrimSpace(m))]
		if !ok {
			return fmt.Errorf("unknown modifier %q", m)
		}
		mods = append(mods, v)
	}
	using := ""
	if len(mods) > 0 {
		using = " using {" + strings.Join(mods, ", ") + "}"
	}
	if code, ok := macKeyCode[strings.ToLower(key)]; ok {
		return osa(fmt.Sprintf("key code %d%s", code, using))
	}
	if len([]rune(key)) != 1 {
		return fmt.Errorf("unknown key %q", key)
	}
	return osa("keystroke " + aqs(key) + using)
}

func osa(stmt string) error {
	out, err := exec.Command("osascript", "-e", `tell application "System Events" to `+stmt).CombinedOutput()
	if err != nil {
		return fmt.Errorf("osascript: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// aqs renders s as an AppleScript double-quoted string literal.
func aqs(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// ---- screen-sharing input: CGEvent, low latency, needs Accessibility ----

// inputPermission asks for Accessibility; without it macOS drops posted events silently.
func inputPermission() error {
	if C.ldTrusted() == 0 {
		return fmt.Errorf("no Accessibility permission: remote mouse/keyboard ignored until granted in System Settings › Privacy & Security")
	}
	return nil
}

const doubleClickGap = 400 * time.Millisecond

type macButton struct {
	down, up, drag C.CGEventType
	btn            C.CGMouseButton
}

var macButtons = map[mouseButton]macButton{
	btnLeft:   {C.kCGEventLeftMouseDown, C.kCGEventLeftMouseUp, C.kCGEventLeftMouseDragged, C.kCGMouseButtonLeft},
	btnRight:  {C.kCGEventRightMouseDown, C.kCGEventRightMouseUp, C.kCGEventRightMouseDragged, C.kCGMouseButtonRight},
	btnMiddle: {C.kCGEventOtherMouseDown, C.kCGEventOtherMouseUp, C.kCGEventOtherMouseDragged, C.kCGMouseButtonCenter},
}

// injector keeps the state macOS wants on every event: the held button (moves
// become drags), the click count (double clicks) and the modifier flags.
type injector struct {
	down     bool
	btn      mouseButton
	clicks   int
	lastDown time.Time
	flags    C.CGEventFlags
}

func (in *injector) inject(e remoteEvent) error {
	switch e.Kind {
	case evMove:
		t, b := C.CGEventType(C.kCGEventMouseMoved), macButtons[btnLeft]
		if in.down {
			b = macButtons[in.btn]
			t = b.drag
		}
		C.ldMouse(t, C.double(e.X), C.double(e.Y), b.btn, 0)
	case evDown, evUp:
		b, ok := macButtons[e.Button]
		if !ok {
			return fmt.Errorf("unknown mouse button %d", e.Button)
		}
		t := b.up
		if e.Kind == evDown {
			t = b.down
			if in.btn == e.Button && time.Since(in.lastDown) < doubleClickGap {
				in.clicks++
			} else {
				in.clicks = 1
			}
			in.lastDown = time.Now()
		}
		in.down, in.btn = e.Kind == evDown, e.Button
		C.ldMouse(t, C.double(e.X), C.double(e.Y), b.btn, C.int(in.clicks))
	case evScroll:
		C.ldScroll(C.int(e.DX), C.int(e.DY))
	case evKeyDown, evKeyUp:
		code, ok := pcToMac()[e.Scan]
		if !ok {
			return fmt.Errorf("no Mac key for scancode %#x", e.Scan)
		}
		if f, ok := macModFlag[code]; ok {
			if e.Kind == evKeyDown {
				in.flags |= f
			} else {
				in.flags &^= f
			}
		}
		C.ldKey(C.CGKeyCode(code), C.bool(e.Kind == evKeyDown), in.flags)
	default:
		return fmt.Errorf("unknown event %q", e.Kind)
	}
	return nil
}

// macModFlag maps modifier key codes to the flag they hold down.
var macModFlag = map[uint16]C.CGEventFlags{
	56: C.kCGEventFlagMaskShift, 60: C.kCGEventFlagMaskShift,
	59: C.kCGEventFlagMaskControl, 62: C.kCGEventFlagMaskControl,
	58: C.kCGEventFlagMaskAlternate, 61: C.kCGEventFlagMaskAlternate,
	55: C.kCGEventFlagMaskCommand, 54: C.kCGEventFlagMaskCommand,
}

// macToPCTable maps Mac virtual key codes (physical positions) to PC set-1
// scancodes. Command is the Windows key.
var macToPCTable = map[uint16]pcScan{
	0: 0x1E, 1: 0x1F, 2: 0x20, 3: 0x21, 4: 0x23, 5: 0x22, 6: 0x2C, 7: 0x2D, 8: 0x2E, 9: 0x2F,
	11: 0x30, 12: 0x10, 13: 0x11, 14: 0x12, 15: 0x13, 16: 0x15, 17: 0x14, 18: 0x02, 19: 0x03,
	20: 0x04, 21: 0x05, 22: 0x07, 23: 0x06, 24: 0x0D, 25: 0x0A, 26: 0x08, 27: 0x0C, 28: 0x09,
	29: 0x0B, 30: 0x1B, 31: 0x18, 32: 0x16, 33: 0x1A, 34: 0x17, 35: 0x19, 36: 0x1C, 37: 0x26,
	38: 0x24, 39: 0x28, 40: 0x25, 41: 0x27, 42: 0x2B, 43: 0x33, 44: 0x35, 45: 0x31, 46: 0x32,
	47: 0x34, 48: 0x0F, 49: 0x39, 51: 0x0E, 53: 0x01,
	54: 0x15C, 55: 0x15B, 56: 0x2A, 57: 0x3A, 58: 0x38, 59: 0x1D, 60: 0x36, 61: 0x138, 62: 0x11D,
	122: 0x3B, 120: 0x3C, 99: 0x3D, 118: 0x3E, 96: 0x3F, 97: 0x40, 98: 0x41, 100: 0x42,
	101: 0x43, 109: 0x44, 103: 0x57, 111: 0x58,
	114: 0x152, 115: 0x147, 116: 0x149, 117: 0x153, 119: 0x14F, 121: 0x151,
	123: 0x14B, 124: 0x14D, 125: 0x150, 126: 0x148,
	65: 0x53, 67: 0x37, 69: 0x4E, 71: 0x45, 75: 0x135, 76: 0x11C, 78: 0x4A,
	82: 0x52, 83: 0x4F, 84: 0x50, 85: 0x51, 86: 0x4B, 87: 0x4C, 88: 0x4D, 89: 0x47, 91: 0x48, 92: 0x49,
}

// macToPC is macToPCTable plus the two keys macOS swaps on ISO keyboards: the
// key left of 1 and the key right of left Shift (PC 0x29 and 0x56).
var macToPC = sync.OnceValue(func() map[uint16]pcScan {
	m := maps.Clone(macToPCTable)
	m[50], m[10] = 0x29, 0x56
	if C.ldISOKeyboard() {
		m[10], m[50] = 0x29, 0x56
	}
	return m
})

var pcToMac = sync.OnceValue(func() map[pcScan]uint16 {
	m := map[pcScan]uint16{}
	for mac, pc := range macToPC() {
		m[pc] = mac
	}
	return m
})

// localToPC: GLFW on macOS reports the Mac virtual key code as the scancode.
func localToPC(sc int) (pcScan, bool) {
	pc, ok := macToPC()[uint16(sc)]
	return pc, ok
}
