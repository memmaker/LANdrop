// UI automation for agents: windows, screen areas, colours, waits and input
// scripts. Every position is in screen coordinates: origin at the top-left of
// the primary display, in points on macOS and physical pixels on Windows, the
// same units screenshots come in, so a screenshot pixel is a coordinate.
// Capture goes through kbinani/screenshot (CoreGraphics / GDI); on macOS it
// needs the Screen Recording permission, or it comes back black.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kbinani/screenshot"
	"golang.org/x/image/draw"
)

// windowID is a top-level window: CGWindowID on macOS, HWND on Windows.
type windowID uint64

type windowState string

const (
	winVisible   windowState = "visible"   // shown, normal size
	winMaximized windowState = "maximized" // Windows only
	winMinimized windowState = "minimized" // Windows only
	winOffscreen windowState = "offscreen" // macOS: minimized, hidden app or another Space
)

type windowInfo struct {
	ID      windowID    `json:"id"`
	Title   string      `json:"title"`
	App     string      `json:"app"`
	PID     int         `json:"pid"`
	X       int         `json:"x"`
	Y       int         `json:"y"`
	W       int         `json:"w"`
	H       int         `json:"h"`
	State   windowState `json:"state"`
	Focused bool        `json:"focused"`
	// Scale is the display scale the window renders at (1 = 96 DPI on Windows,
	// 2 = Retina); its pixels per screen unit when screen units are points.
	Scale float64 `json:"scale"`
	// Elevated: the owning process runs as administrator (Windows); input from
	// a non-elevated LANdrop into it is dropped silently. null = unknown.
	Elevated *bool `json:"elevated,omitempty"`
}

func (w windowInfo) bounds() image.Rectangle { return image.Rect(w.X, w.Y, w.X+w.W, w.Y+w.H) }

func (w windowInfo) shown() bool { return w.State != winMinimized && w.State != winOffscreen }

// windowSel picks a window by what is known about it; every field given must
// match. It is resolved again on every call, so it survives a game recreating
// its window (pid/app/title stay, the id changes).
type windowSel struct {
	ID    windowID `json:"id,omitempty" jsonschema:"window id from the windows tool (changes when the app recreates its window)"`
	PID   int      `json:"pid,omitempty" jsonschema:"owning process id"`
	App   string   `json:"app,omitempty" jsonschema:"owning executable or app name, ignoring case, with or without .exe/.app, e.g. GRW.exe"`
	Title string   `json:"title,omitempty" jsonschema:"substring of the title, ignoring case"`
}

func (s windowSel) empty() bool { return s == windowSel{} }

func (s windowSel) String() string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (s windowSel) match(w windowInfo) bool {
	app := func(n string) string {
		n = strings.ToLower(n)
		return strings.TrimSuffix(strings.TrimSuffix(n, ".exe"), ".app")
	}
	return (s.ID == 0 || w.ID == s.ID) &&
		(s.PID == 0 || w.PID == s.PID) &&
		(s.App == "" || app(w.App) == app(s.App)) &&
		(s.Title == "" || strings.Contains(strings.ToLower(w.Title), strings.ToLower(s.Title)))
}

// find returns the front-most shown match, else the front-most match (a
// minimized window), else an error.
func (s windowSel) find() (windowInfo, error) {
	if s.empty() {
		return windowInfo{}, fmt.Errorf("window: give id, pid, app or title")
	}
	ws, err := listWindows()
	if err != nil {
		return windowInfo{}, err
	}
	var hidden *windowInfo
	for i, w := range ws {
		switch {
		case !s.match(w):
		case w.shown():
			return w, nil
		case hidden == nil:
			hidden = &ws[i]
		}
	}
	if hidden != nil {
		return *hidden, nil
	}
	return windowInfo{}, fmt.Errorf("no window matches %s", s)
}

type windowsArgs struct {
	windowSel
}

func runWindows(a windowsArgs) ([]windowInfo, error) {
	ws, err := listWindows()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ws, func(w windowInfo) bool { return !a.match(w) }), nil
}

// pxRect is a rectangle relative to a window or display.
type pxRect struct {
	X int `json:"x" jsonschema:"left edge, relative to the window or display"`
	Y int `json:"y" jsonschema:"top edge, relative to the window or display"`
	W int `json:"w" jsonschema:"width"`
	H int `json:"h" jsonschema:"height"`
}

// areaArgs picks a screen area: a display or a window, optionally narrowed to
// a rectangle inside it.
type areaArgs struct {
	Display    int        `json:"display,omitempty" jsonschema:"display index, 0 = primary; ignored when window is set"`
	Window     *windowSel `json:"window,omitempty" jsonschema:"a window, by id, pid, app and/or title, looked up again on every call. Captures the window's own pixels, even where other windows cover it, and DirectX/borderless games (not exclusive fullscreen); minimized windows cannot be captured"`
	FromScreen bool       `json:"from_screen,omitempty" jsonschema:"with window: copy the window's frame from the screen instead, including whatever covers it"`
	Rect       *pxRect    `json:"rect,omitempty" jsonschema:"only this rectangle of the window or display, in screen pixels (macOS points) from its top-left corner; clipped to it"`
}

// displayBounds is display i in screen coordinates.
func displayBounds(i int) (image.Rectangle, error) {
	if i < 0 || i >= screenshot.NumActiveDisplays() {
		return image.Rectangle{}, fmt.Errorf("no display %d", i)
	}
	return screenshot.GetDisplayBounds(i), nil
}

// sub is r narrowed to rect (relative to r's top-left), clipped to r.
func sub(r image.Rectangle, rect *pxRect) (image.Rectangle, error) {
	if rect != nil {
		r = image.Rect(rect.X, rect.Y, rect.X+rect.W, rect.Y+rect.H).Add(r.Min).Intersect(r)
	}
	if r.Empty() {
		return r, fmt.Errorf("empty area")
	}
	return r, nil
}

// capture returns the area's pixels and its rectangle in screen coordinates.
func (a areaArgs) capture() (*image.RGBA, image.Rectangle, error) {
	if a.Window == nil {
		b, err := displayBounds(a.Display)
		if err != nil {
			return nil, b, err
		}
		return screenArea(b, a.Rect)
	}
	w, err := a.Window.find()
	if err != nil {
		return nil, image.Rectangle{}, err
	}
	if a.FromScreen {
		return screenArea(w.bounds(), a.Rect)
	}
	if !w.shown() {
		return nil, image.Rectangle{}, fmt.Errorf("window %d is %s; focus_window restores it", w.ID, w.State)
	}
	img, err := captureWindow(w)
	if err != nil {
		return nil, image.Rectangle{}, fmt.Errorf("window capture: %w", err)
	}
	r, err := sub(w.bounds(), a.Rect)
	if err != nil {
		return nil, r, err
	}
	// The window image covers w.bounds() with its top-left at (0, 0).
	return cropRGBA(img, r.Sub(w.bounds().Min)), r, nil
}

func screenArea(base image.Rectangle, rect *pxRect) (*image.RGBA, image.Rectangle, error) {
	r, err := sub(base, rect)
	if err != nil {
		return nil, r, err
	}
	img, err := screenshot.Capture(r.Min.X, r.Min.Y, r.Dx(), r.Dy())
	return img, r, err
}

// cropRGBA copies r out of img into a new image with its origin at (0, 0).
func cropRGBA(img *image.RGBA, r image.Rectangle) *image.RGBA {
	r = r.Intersect(img.Bounds())
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Copy(out, image.Point{}, img, r, draw.Src, nil)
	return out
}

// fitRGBA scales img to w x h; a window capture can differ from the window's
// frame in screen units by its scale factor or a pixel of border.
func fitRGBA(img *image.RGBA, w, h int) *image.RGBA {
	if img.Bounds().Dx() == w && img.Bounds().Dy() == h {
		return img
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(out, out.Bounds(), img, img.Bounds(), draw.Src, nil)
	return out
}

// maxZoom bounds the zoom factor so one screenshot stays a sane size.
const maxZoom = 8

// zoomRGBA scales img by z (0 or 1 = unchanged).
func zoomRGBA(img *image.RGBA, z float64) (*image.RGBA, error) {
	if z == 0 || z == 1 {
		return img, nil
	}
	if z < 0 || z > maxZoom {
		return nil, fmt.Errorf("zoom must be within 0..%d", maxZoom)
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(b.Dx())*z)), max(1, int(float64(b.Dy())*z))))
	scaler := draw.Scaler(draw.ApproxBiLinear)
	if z > 1 {
		scaler = draw.NearestNeighbor // keep pixels crisp when enlarging
	}
	scaler.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	return dst, nil
}

// shot captures a zoomed PNG of the area.
func shot(a areaArgs, zoom float64) ([]byte, error) {
	img, _, err := a.capture()
	if err != nil {
		return nil, err
	}
	if img, err = zoomRGBA(img, zoom); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const (
	maxBurst      = 20 // screenshots in one call
	maxBurstPause = 10 * time.Second
)

// captureShots takes a.Count screenshots (default 1), IntervalMs apart.
func captureShots(a screenshotArgs) ([][]byte, error) {
	n := cmp.Or(a.Count, 1)
	pause := time.Duration(a.IntervalMs) * time.Millisecond
	if n < 1 || n > maxBurst || pause < 0 || pause > maxBurstPause {
		return nil, fmt.Errorf("count must be within 1..%d and interval_ms within 0..%d", maxBurst, maxBurstPause.Milliseconds())
	}
	var out [][]byte
	for i := range n {
		if i > 0 {
			time.Sleep(pause)
		}
		png, err := shot(a.areaArgs, a.Zoom)
		if err != nil {
			return nil, err
		}
		out = append(out, png)
	}
	return out, nil
}

// ---- colour ----

// rgbHex is a colour as "#rrggbb".
type rgbHex string

func hexOf(c color.RGBA) rgbHex { return rgbHex(fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)) }

func (h rgbHex) rgba() (color.RGBA, error) {
	s := strings.TrimPrefix(string(h), "#")
	v, err := strconv.ParseUint(s, 16, 32)
	if len(s) != 6 || err != nil {
		return color.RGBA{}, fmt.Errorf("colour %q is not #rrggbb", h)
	}
	return color.RGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}, nil
}

type colorShare struct {
	Color rgbHex  `json:"color"`
	Share float64 `json:"share"` // fraction of the area's pixels, 0..1
}

type areaColor struct {
	Dominant colorShare   `json:"dominant"`
	Top      []colorShare `json:"top"` // up to topColors buckets, largest first
	Mean     rgbHex       `json:"mean"`
}

const (
	bucketBits = 4 // per channel: 4096 buckets of 16 shades
	topColors  = 5
)

// colorsOf buckets the pixels by colour; each bucket reports the mean colour
// of its pixels.
func colorsOf(img *image.RGBA) areaColor {
	type acc struct{ n, r, g, b int }
	buckets := map[int]*acc{}
	var all acc
	for i := 0; i+3 < len(img.Pix); i += 4 {
		r, g, b := int(img.Pix[i]), int(img.Pix[i+1]), int(img.Pix[i+2])
		k := r>>(8-bucketBits)<<(2*bucketBits) | g>>(8-bucketBits)<<bucketBits | b>>(8-bucketBits)
		a := buckets[k]
		if a == nil {
			a = &acc{}
			buckets[k] = a
		}
		a.n, a.r, a.g, a.b = a.n+1, a.r+r, a.g+g, a.b+b
		all.n, all.r, all.g, all.b = all.n+1, all.r+r, all.g+g, all.b+b
	}
	mean := func(a acc) rgbHex {
		return hexOf(color.RGBA{R: uint8(a.r / a.n), G: uint8(a.g / a.n), B: uint8(a.b / a.n)})
	}
	var out areaColor
	if all.n == 0 {
		return out
	}
	list := make([]acc, 0, len(buckets))
	for _, a := range buckets {
		list = append(list, *a)
	}
	slices.SortFunc(list, func(a, b acc) int { return b.n - a.n })
	for _, a := range list[:min(topColors, len(list))] {
		out.Top = append(out.Top, colorShare{Color: mean(a), Share: float64(a.n) / float64(all.n)})
	}
	out.Dominant, out.Mean = out.Top[0], mean(all)
	return out
}

// shareNear is the fraction of pixels within tol (Euclidean RGB distance) of c.
func shareNear(img *image.RGBA, c color.RGBA, tol int) float64 {
	n, hit := 0, 0
	for i := 0; i+3 < len(img.Pix); i += 4 {
		dr, dg, db := int(img.Pix[i])-int(c.R), int(img.Pix[i+1])-int(c.G), int(img.Pix[i+2])-int(c.B)
		if dr*dr+dg*dg+db*db <= tol*tol {
			hit++
		}
		n++
	}
	return float64(hit) / float64(max(n, 1))
}

// changedShare is the fraction of pixels of b that differ from a by more than
// pixelDiff in some channel. Different sizes (a resized window) count as all changed.
func changedShare(a, b *image.RGBA) float64 {
	if a.Bounds().Size() != b.Bounds().Size() {
		return 1
	}
	const pixelDiff = 24 // ignores dithering and compression noise
	n, hit := 0, 0
	for i := 0; i+3 < len(a.Pix); i += 4 {
		for c := range 3 {
			if d := int(a.Pix[i+c]) - int(b.Pix[i+c]); d > pixelDiff || d < -pixelDiff {
				hit++
				break
			}
		}
		n++
	}
	return float64(hit) / float64(max(n, 1))
}

// ---- wait ----

type waitCond string

const (
	waitChange   waitCond = "change"    // share of pixels differ from the first capture
	waitColor    waitCond = "color"     // share of pixels are near color
	waitText     waitCond = "text"      // OCR finds text
	waitTextGone waitCond = "text_gone" // OCR no longer finds text
)

type waitArgs struct {
	areaArgs
	Until      waitCond `json:"until" jsonschema:"change: wait until share of the area's pixels differ from when the wait began (default share 0.01); color: wait until share of its pixels are within tolerance of color (default share 0.5); text / text_gone: wait until text appears in / disappears from the area, read by OCR as in read_text"`
	Text       string   `json:"text,omitempty" jsonschema:"for until=text or text_gone: text to look for, a case-insensitive substring of the recognised text (words joined by spaces, lines by newlines)"`
	Zoom       float64  `json:"zoom,omitempty" jsonschema:"for until=text or text_gone: enlarge before recognising, as in read_text; default 2"`
	Color      rgbHex   `json:"color,omitempty" jsonschema:"for until=color: target colour as #rrggbb, e.g. #008080 for teal; use area_color to sample a real one"`
	Tolerance  int      `json:"tolerance,omitempty" jsonschema:"for until=color: max RGB distance (Euclidean, 0..441) a pixel may be from color; default 40"`
	Share      float64  `json:"share,omitempty" jsonschema:"fraction 0..1 of the area's pixels the condition needs"`
	Timeout    int      `json:"timeout,omitempty" jsonschema:"seconds to wait at most, up to 540; default 60"`
	IntervalMs int      `json:"interval_ms,omitempty" jsonschema:"milliseconds between captures, at least 50; default 250"`
}

type waitResult struct {
	Met     bool      `json:"met"`            // false = timed out
	AfterMs int64     `json:"after_ms"`       // since the wait began
	Share   float64   `json:"share"`          // last measured share (changed or near the colour)
	Colors  areaColor `json:"colors"`         // the area's colours at the end
	Text    string    `json:"text,omitempty"` // for until=text/text_gone: the area's text at the end
}

const (
	defaultTolerance    = 40
	defaultColorShare   = 0.5
	defaultChangeShare  = 0.01
	defaultWaitTimeout  = 60
	maxWaitTimeout      = 540 // below request's 10-minute read deadline
	defaultWaitInterval = 250 * time.Millisecond
	minWaitInterval     = 50 * time.Millisecond
)

func runWait(a waitArgs) (waitResult, error) {
	var target color.RGBA
	share := a.Share
	switch a.Until {
	case waitChange:
		share = cmp.Or(share, defaultChangeShare)
	case waitColor:
		c, err := a.Color.rgba()
		if err != nil {
			return waitResult{}, err
		}
		target, share = c, cmp.Or(share, defaultColorShare)
	case waitText, waitTextGone:
		if a.Text == "" {
			return waitResult{}, fmt.Errorf("until=%s needs text", a.Until)
		}
		if a.Zoom < 0 || a.Zoom > maxZoom {
			return waitResult{}, fmt.Errorf("zoom must be within 0..%d", maxZoom)
		}
		share = 1
	default:
		return waitResult{}, fmt.Errorf("until must be change, color, text or text_gone, not %q", a.Until)
	}
	timeout := time.Duration(cmp.Or(a.Timeout, defaultWaitTimeout)) * time.Second
	if timeout > maxWaitTimeout*time.Second {
		return waitResult{}, fmt.Errorf("timeout must be at most %d s", maxWaitTimeout)
	}
	interval := max(minWaitInterval, time.Duration(a.IntervalMs)*time.Millisecond)
	if a.IntervalMs == 0 {
		interval = defaultWaitInterval
	}
	tol := cmp.Or(a.Tolerance, defaultTolerance)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	defer unregisterJob(registerJob(cancel, jobInfo{From: "agent", Line: "wait for screen area " + string(a.Until), Started: time.Now()}))
	start := time.Now()
	first, _, err := a.capture()
	if err != nil {
		return waitResult{}, err
	}
	img := first
	for {
		var got float64
		var text string
		switch a.Until {
		case waitColor:
			got = shareNear(img, target, tol)
		case waitChange:
			got = changedShare(first, img)
		default:
			t, err := readImage(img, a.Rect, a.Zoom)
			if err != nil {
				return waitResult{}, err
			}
			if t.hasText(a.Text) == (a.Until == waitText) {
				got = 1
			}
			text = t.Text
		}
		if got >= share || ctx.Err() != nil {
			return waitResult{Met: got >= share, AfterMs: time.Since(start).Milliseconds(), Share: got, Colors: colorsOf(img), Text: text}, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
		if img, _, err = a.capture(); err != nil {
			return waitResult{}, err
		}
	}
}

// ---- focus ----

type focusArgs struct {
	Window         windowSel `json:"window" jsonschema:"the window, by id, pid, app and/or title"`
	MinimizeOthers bool      `json:"minimize_others,omitempty" jsonschema:"if the OS refuses to focus it, minimize every other app's windows (macOS: hide the other apps) and try again"`
}

type focusResult struct {
	Focused         bool       `json:"focused"`                    // the window has keyboard focus now
	Method          string     `json:"method,omitempty"`           // what got it there
	Refused         string     `json:"refused,omitempty"`          // why the OS said no
	MinimizedOthers int        `json:"minimized_others,omitempty"` // windows moved out of the way
	Window          windowInfo `json:"window"`                     // the window as it is now
}

// focusSettle is how long the window manager gets before focus is checked.
const focusSettle = 150 * time.Millisecond

func runFocus(a focusArgs) (focusResult, error) {
	w, err := a.Window.find()
	if err != nil {
		return focusResult{}, err
	}
	var r focusResult
	r.Method, err = raiseWindow(w)
	if err != nil && a.MinimizeOthers {
		r.Refused = err.Error()
		ws, _ := listWindows()
		for _, o := range ws {
			if o.PID != w.PID && o.shown() && minimizeWindow(o) == nil {
				r.MinimizedOthers++
			}
		}
		r.Method, err = raiseWindow(w)
		if err == nil {
			r.Method += " after minimizing others"
		}
	}
	if err != nil {
		r.Refused = err.Error()
	}
	time.Sleep(focusSettle)
	if now, err := (windowSel{ID: w.ID}).find(); err == nil {
		r.Window = now
	}
	r.Focused = r.Window.Focused
	return r, nil
}

// ---- wait for a window ----

type windowCond string

const (
	windowAppears windowCond = "appears" // a matching window exists and is shown
	windowGone    windowCond = "gone"    // no matching window is shown
	windowFocused windowCond = "focused" // a matching window has focus
)

type waitWindowArgs struct {
	Window     windowSel  `json:"window" jsonschema:"the window, by id, pid, app and/or title"`
	Until      windowCond `json:"until" jsonschema:"appears: a matching window is shown (not minimized or offscreen); gone: none is shown any more (closed, minimized or the process ended); focused: a matching window has focus"`
	Timeout    int        `json:"timeout,omitempty" jsonschema:"seconds to wait at most, up to 540; default 60"`
	IntervalMs int        `json:"interval_ms,omitempty" jsonschema:"milliseconds between checks, at least 50; default 250"`
}

type windowWait struct {
	Met     bool        `json:"met"` // false = timed out
	AfterMs int64       `json:"after_ms"`
	Window  *windowInfo `json:"window,omitempty"` // the matching window at the end, if any
}

func runWaitWindow(a waitWindowArgs) (windowWait, error) {
	if a.Window.empty() {
		return windowWait{}, fmt.Errorf("window needs id, pid, app or title")
	}
	switch a.Until {
	case windowAppears, windowGone, windowFocused:
	default:
		return windowWait{}, fmt.Errorf("until must be appears, gone or focused, not %q", a.Until)
	}
	timeout := time.Duration(cmp.Or(a.Timeout, defaultWaitTimeout)) * time.Second
	if timeout > maxWaitTimeout*time.Second {
		return windowWait{}, fmt.Errorf("timeout must be at most %d s", maxWaitTimeout)
	}
	interval := max(minWaitInterval, time.Duration(a.IntervalMs)*time.Millisecond)
	if a.IntervalMs == 0 {
		interval = defaultWaitInterval
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	defer unregisterJob(registerJob(cancel, jobInfo{From: "agent", Line: "wait for window " + string(a.Until), Started: time.Now()}))
	start := time.Now()
	for {
		ws, err := listWindows()
		if err != nil {
			return windowWait{}, err
		}
		var match *windowInfo
		met := a.Until == windowGone
		for _, w := range ws {
			if !a.Window.match(w) || !w.shown() {
				continue
			}
			if match == nil || (w.Focused && !match.Focused) {
				match = &w
			}
			switch a.Until {
			case windowAppears:
				met = true
			case windowGone:
				met = false
			case windowFocused:
				met = met || w.Focused
			}
		}
		if met || ctx.Err() != nil {
			return windowWait{Met: met, AfterMs: time.Since(start).Milliseconds(), Window: match}, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
	}
}
