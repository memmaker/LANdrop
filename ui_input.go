// Agent input: single actions or timed scripts of mouse, key and text steps,
// sent as real input (to the focused window) or posted to one window in the
// background. Keys go as virtual keys or as scan codes, which games that read
// raw input need.
package main

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"
)

type keyMode string

const (
	keyModeVK   keyMode = "vk"   // virtual keys; layout-aware characters
	keyModeScan keyMode = "scan" // physical scan codes (US layout names), for games
)

type keyAction string

const (
	keyPress keyAction = "press" // down, hold_ms, up
	keyDown  keyAction = "down"
	keyUp    keyAction = "up"
)

// inputStep is one action: a mouse action, then text and/or a key. It is both
// the MCP parameter and the wire format.
type inputStep struct {
	Text    string      `json:"text,omitempty" jsonschema:"literal text to type"`
	Key     string      `json:"key,omitempty" jsonschema:"one key or chord joined by +, e.g. enter, tab, f5, cmd+c, ctrl+shift+t; names: letters, digits, f1-f12, enter, esc, tab, space, backspace, delete, insert, home, end, pageup, pagedown, up, down, left, right, shift, ctrl, alt, win/cmd, rshift, rctrl, ralt, capslock, num0-num9, symbols like - = [ ] ; ' , . /"`
	KeyMode keyMode     `json:"key_mode,omitempty" jsonschema:"vk (default): virtual keys, characters follow the machine's layout; scan: hardware scan codes by US-layout position, which games reading raw input or DirectInput need. On macOS keys are always physical key codes, and vk presses without hold go through System Events"`
	Action  keyAction   `json:"key_action,omitempty" jsonschema:"for key: press (default: down, hold_ms, up), down (hold it until a later step sends up) or up"`
	HoldMs  int         `json:"hold_ms,omitempty" jsonschema:"for key_action press: how long the key (and its modifiers) stay down, e.g. 150 for menus that need a held press; default 0"`
	GapMs   int         `json:"key_gap_ms,omitempty" jsonschema:"pause between successive key events (modifier down, key down, key up, each typed character); default 0, games often need 20-50"`
	Mouse   mouseAction `json:"mouse,omitempty" jsonschema:"mouse action, done before text/key: move, click, double, down, up (down, move..., up = drag), scroll"`
	X       float64     `json:"x,omitempty" jsonschema:"pointer x: 0..1 across the display, or with window, pixels from the window's left edge (as in its screenshot at zoom 1)"`
	Y       float64     `json:"y,omitempty" jsonschema:"pointer y: 0..1 down the display, or with window, pixels from the window's top edge"`
	Display int         `json:"display,omitempty" jsonschema:"display index for x, y without window; 0 = primary"`
	Window  *windowSel  `json:"window,omitempty" jsonschema:"a window, by id, pid, app and/or title, looked up again for this step: makes x, y pixels inside it, and is the target of background input and of capture"`
	Button  string      `json:"button,omitempty" jsonschema:"left (default), right or middle"`
	DX      float32     `json:"dx,omitempty" jsonschema:"horizontal scroll for mouse=scroll, about 10 per wheel notch"`
	DY      float32     `json:"dy,omitempty" jsonschema:"vertical scroll for mouse=scroll, about 10 per wheel notch; positive scrolls up"`
	// Background posts the input to window's message queue instead of sending
	// real input: no focus change, the person at the machine is not interrupted.
	Background bool    `json:"background,omitempty" jsonschema:"Windows: post the input to window (required) without focusing it or moving the real pointer. Many games ignore posted input; regular apps mostly accept it"`
	DelayMs    int     `json:"delay_ms,omitempty" jsonschema:"in steps: milliseconds to wait before this step, up to 60000; a step with only a delay just waits"`
	Capture    bool    `json:"capture,omitempty" jsonschema:"in steps: after this step's input, take a screenshot of window (or display) and rect, returned in order with the result"`
	Rect       *pxRect `json:"rect,omitempty" jsonschema:"for capture: only this rectangle of the window or display"`
	Zoom       float64 `json:"zoom,omitempty" jsonschema:"for capture: scale of the screenshot; default 1"`
}

func (s inputStep) acts() bool { return s.Mouse != "" || s.Text != "" || s.Key != "" }

// inputScript is the "input" op: one step, or Steps in order.
type inputScript struct {
	inputStep
	Steps []inputStep `json:"steps,omitempty" jsonschema:"a script: these steps run in order on the machine, each after its delay_ms, instead of the single action; stops at the first failing step. Any step can be a mouse action, a key or text, so clicks chain like keys; a step with capture takes a screenshot"`
}

// maxStepDelay bounds one step's delay and hold; a whole script must finish
// within the request's read deadline.
const maxStepDelay = 60 * time.Second

// agentInput serializes agent input. One injector for all requests, so a
// "down" in one call and a "move" in the next make a drag.
var agentInput struct {
	sync.Mutex
	injector
}

// runInput runs a, or its steps in order, and returns the screenshots that
// capture steps took.
func runInput(a inputScript) ([][]byte, error) {
	steps := a.Steps
	if len(steps) == 0 {
		steps = []inputStep{a.inputStep}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer unregisterJob(registerJob(cancel, jobInfo{From: "agent", Line: fmt.Sprintf("input, %d steps", len(steps)), Started: time.Now()}))
	var shots [][]byte
	for i, s := range steps {
		if err := pause(ctx, s.DelayMs, "delay_ms"); err != nil {
			return shots, fmt.Errorf("step %d: %w", i, err)
		}
		if !s.acts() && !s.Capture && s.DelayMs == 0 && len(a.Steps) == 0 {
			return nil, fmt.Errorf("nothing to send")
		}
		if s.acts() {
			if err := runStep(ctx, s); err != nil {
				return shots, fmt.Errorf("step %d: %w", i, err)
			}
		}
		if s.Capture {
			area := areaArgs{Display: s.Display, Window: s.Window, Rect: s.Rect}
			png, err := shot(area, s.Zoom)
			if err != nil {
				return shots, fmt.Errorf("step %d capture: %w", i, err)
			}
			shots = append(shots, png)
		}
	}
	return shots, nil
}

// pause waits ms milliseconds unless the kill switch fires.
func pause(ctx context.Context, ms int, what string) error {
	d := time.Duration(ms) * time.Millisecond
	if d < 0 || d > maxStepDelay {
		return fmt.Errorf("%s must be within 0..%d", what, maxStepDelay.Milliseconds())
	}
	if d == 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("stopped by the kill switch")
	case <-time.After(d):
		return nil
	}
}

func runStep(ctx context.Context, s inputStep) error {
	var w *windowInfo
	if s.Window != nil {
		found, err := s.Window.find()
		if err != nil {
			return err
		}
		w = &found
		if !s.Background && found.Elevated != nil && *found.Elevated && !selfElevated() {
			return fmt.Errorf("window %d belongs to an elevated process and LANdrop is not elevated: Windows drops the input", found.ID)
		}
	}
	if s.Background && w == nil {
		return fmt.Errorf("background input needs window")
	}
	if err := inputPermission(); err != nil && !s.Background {
		return err
	}
	agentInput.Lock()
	defer agentInput.Unlock()
	if s.Mouse != "" {
		if err := mouseStep(s, w); err != nil {
			return err
		}
	}
	if s.Text != "" {
		if err := textStep(ctx, s, w); err != nil {
			return err
		}
	}
	if s.Key != "" {
		return keyStep(ctx, s, w)
	}
	return nil
}

// point is the step's x, y in screen coordinates.
func (s inputStep) point(w *windowInfo) (image.Point, error) {
	if w != nil {
		return image.Pt(w.X+int(s.X), w.Y+int(s.Y)), nil
	}
	if s.X < 0 || s.X > 1 || s.Y < 0 || s.Y > 1 {
		return image.Point{}, fmt.Errorf("x and y must be within 0..1 without window")
	}
	b, err := displayBounds(s.Display)
	if err != nil {
		return image.Point{}, err
	}
	return image.Pt(b.Min.X+int(s.X*float64(b.Dx())), b.Min.Y+int(s.Y*float64(b.Dy()))), nil
}

func mouseStep(s inputStep, w *windowInfo) error {
	kinds, ok := mouseSteps[s.Mouse]
	if !ok {
		return fmt.Errorf("unknown mouse action %q", s.Mouse)
	}
	b, ok := buttonNames[s.Button]
	if !ok {
		return fmt.Errorf("unknown mouse button %q", s.Button)
	}
	p, err := s.point(w)
	if err != nil {
		return err
	}
	for _, k := range kinds {
		e := remoteEvent{Kind: k, Button: b}
		if k == evScroll {
			e.DX, e.DY = s.DX, s.DY
		}
		if s.Background {
			err = postMouse(w.ID, p, e)
		} else {
			e.X, e.Y = deskFraction(p)
			e.desk = true
			err = agentInput.inject(e)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// keyEv is one key going down or up.
type keyEv struct {
	name string
	down bool
}

// chordEvents expands a chord like "ctrl+shift+t" for an action: modifiers
// down, the key, modifiers up in reverse. hold marks where press waits.
func chordEvents(chord string, action keyAction) (evs []keyEv, hold int, err error) {
	parts := strings.Split(strings.ToLower(chord), "+")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
		if parts[i] == "" && i == len(parts)-1 && len(parts) > 1 {
			parts[i] = "+" // "shift++" is not a thing; "+" alone is a key name
		}
	}
	switch cmp.Or(action, keyPress) {
	case keyDown:
		for _, p := range parts {
			evs = append(evs, keyEv{p, true})
		}
		return evs, len(evs), nil
	case keyUp:
		for i := len(parts) - 1; i >= 0; i-- {
			evs = append(evs, keyEv{parts[i], false})
		}
		return evs, 0, nil
	case keyPress:
		for _, p := range parts {
			evs = append(evs, keyEv{p, true})
		}
		hold = len(evs)
		for i := len(parts) - 1; i >= 0; i-- {
			evs = append(evs, keyEv{parts[i], false})
		}
		return evs, hold, nil
	}
	return nil, 0, fmt.Errorf("unknown key_action %q", action)
}

func keyStep(ctx context.Context, s inputStep, w *windowInfo) error {
	mode := cmp.Or(s.KeyMode, keyModeVK)
	if mode != keyModeVK && mode != keyModeScan {
		return fmt.Errorf("unknown key_mode %q", mode)
	}
	plain := mode == keyModeVK && !s.Background && cmp.Or(s.Action, keyPress) == keyPress && s.HoldMs == 0 && s.GapMs == 0
	if plain {
		return sendInput(inputStep{Key: s.Key}) // the platform's own chord path
	}
	evs, hold, err := chordEvents(s.Key, s.Action)
	if err != nil {
		return err
	}
	for i, e := range evs {
		if i == hold && s.HoldMs > 0 {
			if err := pause(ctx, s.HoldMs, "hold_ms"); err != nil {
				return err
			}
		} else if i > 0 {
			if err := pause(ctx, s.GapMs, "key_gap_ms"); err != nil {
				return err
			}
		}
		if err := emitKey(e, mode, s.Background, w); err != nil {
			return err
		}
	}
	return nil
}

// emitKey sends one key event in mode, or posts it to w in the background.
func emitKey(e keyEv, mode keyMode, background bool, w *windowInfo) error {
	sc, ok := keyScan[e.name]
	if background {
		return postKey(w.ID, e.name, sc, e.down)
	}
	if mode == keyModeScan {
		if !ok {
			return fmt.Errorf("unknown key %q", e.name)
		}
		k := evKeyUp
		if e.down {
			k = evKeyDown
		}
		return agentInput.inject(remoteEvent{Kind: k, Scan: sc})
	}
	return vkKey(e.name, e.down)
}

func textStep(ctx context.Context, s inputStep, w *windowInfo) error {
	mode := cmp.Or(s.KeyMode, keyModeVK)
	if mode == keyModeVK && !s.Background && s.GapMs == 0 {
		return sendInput(inputStep{Text: s.Text})
	}
	for i, r := range s.Text {
		if i > 0 {
			if err := pause(ctx, s.GapMs, "key_gap_ms"); err != nil {
				return err
			}
		}
		var err error
		switch {
		case s.Background:
			err = postChar(w.ID, r)
		case mode == keyModeVK:
			err = sendInput(inputStep{Text: string(r)})
		default:
			err = scanRune(ctx, r, s.GapMs)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// scanRune types r by scan codes on a US layout, with shift when needed.
func scanRune(ctx context.Context, r rune, gapMs int) error {
	name, shift, ok := runeKey(r)
	if !ok {
		return fmt.Errorf("cannot type %q by scan code; use key_mode vk", r)
	}
	evs := []keyEv{{name, true}, {name, false}}
	if shift {
		evs = []keyEv{{"shift", true}, {name, true}, {name, false}, {"shift", false}}
	}
	for i, e := range evs {
		if i > 0 {
			if err := pause(ctx, gapMs, "key_gap_ms"); err != nil {
				return err
			}
		}
		if err := emitKey(e, keyModeScan, false, nil); err != nil {
			return err
		}
	}
	return nil
}
