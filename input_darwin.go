// Keyboard input on macOS via System Events (osascript). Needs the Accessibility
// permission for LANdrop, or the events are silently dropped.
package main

/*
#cgo LDFLAGS: -framework ApplicationServices
#include <ApplicationServices/ApplicationServices.h>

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
	"os/exec"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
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
		code, ok := macVK[e.Key]
		if !ok {
			return fmt.Errorf("unmapped key %q", e.Key)
		}
		if f, ok := macModFlag[e.Key]; ok {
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

var macModFlag = map[fyne.KeyName]C.CGEventFlags{
	desktop.KeyShiftLeft: C.kCGEventFlagMaskShift, desktop.KeyShiftRight: C.kCGEventFlagMaskShift,
	desktop.KeyControlLeft: C.kCGEventFlagMaskControl, desktop.KeyControlRight: C.kCGEventFlagMaskControl,
	desktop.KeyAltLeft: C.kCGEventFlagMaskAlternate, desktop.KeyAltRight: C.kCGEventFlagMaskAlternate,
	desktop.KeySuperLeft: C.kCGEventFlagMaskCommand, desktop.KeySuperRight: C.kCGEventFlagMaskCommand,
}

// macVK maps Fyne key names to ANSI virtual key codes (physical positions).
var macVK = map[fyne.KeyName]uint16{
	fyne.KeyA: 0, fyne.KeyS: 1, fyne.KeyD: 2, fyne.KeyF: 3, fyne.KeyH: 4, fyne.KeyG: 5, fyne.KeyZ: 6, fyne.KeyX: 7,
	fyne.KeyC: 8, fyne.KeyV: 9, fyne.KeyB: 11, fyne.KeyQ: 12, fyne.KeyW: 13, fyne.KeyE: 14, fyne.KeyR: 15,
	fyne.KeyY: 16, fyne.KeyT: 17, fyne.Key1: 18, fyne.Key2: 19, fyne.Key3: 20, fyne.Key4: 21, fyne.Key6: 22,
	fyne.Key5: 23, fyne.KeyEqual: 24, fyne.Key9: 25, fyne.Key7: 26, fyne.KeyMinus: 27, fyne.Key8: 28,
	fyne.Key0: 29, fyne.KeyRightBracket: 30, fyne.KeyO: 31, fyne.KeyU: 32, fyne.KeyLeftBracket: 33,
	fyne.KeyI: 34, fyne.KeyP: 35, fyne.KeyReturn: 36, fyne.KeyL: 37, fyne.KeyJ: 38, fyne.KeyApostrophe: 39,
	fyne.KeyK: 40, fyne.KeySemicolon: 41, fyne.KeyBackslash: 42, fyne.KeyComma: 43, fyne.KeySlash: 44,
	fyne.KeyN: 45, fyne.KeyM: 46, fyne.KeyPeriod: 47, fyne.KeyTab: 48, fyne.KeySpace: 49, fyne.KeyBackTick: 50,
	fyne.KeyBackspace: 51, fyne.KeyEscape: 53, fyne.KeyEnter: 76,
	desktop.KeySuperRight: 54, desktop.KeySuperLeft: 55, desktop.KeyShiftLeft: 56, desktop.KeyCapsLock: 57,
	desktop.KeyAltLeft: 58, desktop.KeyControlLeft: 59, desktop.KeyShiftRight: 60, desktop.KeyAltRight: 61,
	desktop.KeyControlRight: 62,
	fyne.KeyF1:              122, fyne.KeyF2: 120, fyne.KeyF3: 99, fyne.KeyF4: 118, fyne.KeyF5: 96, fyne.KeyF6: 97,
	fyne.KeyF7: 98, fyne.KeyF8: 100, fyne.KeyF9: 101, fyne.KeyF10: 109, fyne.KeyF11: 103, fyne.KeyF12: 111,
	fyne.KeyHome: 115, fyne.KeyPageUp: 116, fyne.KeyDelete: 117, fyne.KeyEnd: 119, fyne.KeyPageDown: 121,
	fyne.KeyLeft: 123, fyne.KeyRight: 124, fyne.KeyDown: 125, fyne.KeyUp: 126,
}
