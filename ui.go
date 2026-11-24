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
}

func (w windowInfo) bounds() image.Rectangle { return image.Rect(w.X, w.Y, w.X+w.W, w.Y+w.H) }

func findWindow(id windowID) (windowInfo, error) {
	ws, err := listWindows()
	if err != nil {
		return windowInfo{}, err
	}
	i := slices.IndexFunc(ws, func(w windowInfo) bool { return w.ID == id })
	if i < 0 {
		return windowInfo{}, fmt.Errorf("no window %d", id)
	}
	return ws[i], nil
}

type windowsArgs struct {
	Title string `json:"title,omitempty" jsonschema:"only windows whose title or app name contains this, ignoring case; empty = all"`
}

func runWindows(a windowsArgs) ([]windowInfo, error) {
	ws, err := listWindows()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(a.Title)
	return slices.DeleteFunc(ws, func(w windowInfo) bool {
		return !strings.Contains(strings.ToLower(w.Title), q) && !strings.Contains(strings.ToLower(w.App), q)
	}), nil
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
	Display int      `json:"display,omitempty" jsonschema:"display index, 0 = primary; ignored when window is set"`
	Window  windowID `json:"window,omitempty" jsonschema:"window id from the windows tool: the area is that window's frame as it shows on screen, so anything overlapping it is captured too"`
	Rect    *pxRect  `json:"rect,omitempty" jsonschema:"only this rectangle of the window or display, in screen pixels (macOS points) from its top-left corner; clipped to it"`
}

func (a areaArgs) resolve() (image.Rectangle, error) {
	var base image.Rectangle
	if a.Window != 0 {
		w, err := findWindow(a.Window)
		if err != nil {
			return base, err
		}
		base = w.bounds()
	} else {
		if a.Display < 0 || a.Display >= screenshot.NumActiveDisplays() {
			return base, fmt.Errorf("no display %d", a.Display)
		}
		base = screenshot.GetDisplayBounds(a.Display)
	}
	if a.Rect != nil {
		r := image.Rect(a.Rect.X, a.Rect.Y, a.Rect.X+a.Rect.W, a.Rect.Y+a.Rect.H).Add(base.Min)
		base = r.Intersect(base)
	}
	if base.Empty() {
		return base, fmt.Errorf("empty area")
	}
	return base, nil
}

func (a areaArgs) capture() (*image.RGBA, error) {
	r, err := a.resolve()
	if err != nil {
		return nil, err
	}
	return screenshot.Capture(r.Min.X, r.Min.Y, r.Dx(), r.Dy())
}

// maxZoom bounds the zoom factor so one screenshot stays a sane size.
const maxZoom = 8

func captureArea(a screenshotArgs) ([]byte, error) {
	img, err := a.areaArgs.capture()
	if err != nil {
		return nil, err
	}
	var out image.Image = img
	if z := a.Zoom; z != 0 && z != 1 {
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
		out = dst
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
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
	waitChange waitCond = "change" // share of pixels differ from the first capture
	waitColor  waitCond = "color"  // share of pixels are near color
)

type waitArgs struct {
	areaArgs
	Until      waitCond `json:"until" jsonschema:"change: wait until share of the area's pixels differ from when the wait began (default share 0.01); color: wait until share of its pixels are within tolerance of color (default share 0.5)"`
	Color      rgbHex   `json:"color,omitempty" jsonschema:"for until=color: target colour as #rrggbb, e.g. #008080 for teal; use area_color to sample a real one"`
	Tolerance  int      `json:"tolerance,omitempty" jsonschema:"for until=color: max RGB distance (Euclidean, 0..441) a pixel may be from color; default 40"`
	Share      float64  `json:"share,omitempty" jsonschema:"fraction 0..1 of the area's pixels the condition needs"`
	Timeout    int      `json:"timeout,omitempty" jsonschema:"seconds to wait at most, up to 540; default 60"`
	IntervalMs int      `json:"interval_ms,omitempty" jsonschema:"milliseconds between captures, at least 50; default 250"`
}

type waitResult struct {
	Met     bool      `json:"met"`      // false = timed out
	AfterMs int64     `json:"after_ms"` // since the wait began
	Share   float64   `json:"share"`    // last measured share (changed or near the colour)
	Colors  areaColor `json:"colors"`   // the area's colours at the end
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
	default:
		return waitResult{}, fmt.Errorf("until must be change or color, not %q", a.Until)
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
	first, err := a.capture()
	if err != nil {
		return waitResult{}, err
	}
	img := first
	for {
		var got float64
		if a.Until == waitColor {
			got = shareNear(img, target, tol)
		} else {
			got = changedShare(first, img)
		}
		if got >= share || ctx.Err() != nil {
			return waitResult{Met: got >= share, AfterMs: time.Since(start).Milliseconds(), Share: got, Colors: colorsOf(img)}, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
		if img, err = a.capture(); err != nil {
			return waitResult{}, err
		}
	}
}

// ---- input scripts ----

// maxStepDelay bounds one step's delay; a whole script must finish within the
// request's read deadline.
const maxStepDelay = 60 * time.Second

// runInput runs a, or its steps in order, each after its delay.
func runInput(a inputArgs) error {
	if len(a.Steps) == 0 {
		return runStep(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer unregisterJob(registerJob(cancel, jobInfo{From: "agent", Line: fmt.Sprintf("input script, %d steps", len(a.Steps)), Started: time.Now()}))
	for i, s := range a.Steps {
		if len(s.Steps) > 0 {
			return fmt.Errorf("step %d: steps do not nest", i)
		}
		d := time.Duration(s.DelayMs) * time.Millisecond
		if d < 0 || d > maxStepDelay {
			return fmt.Errorf("step %d: delay_ms must be within 0..%d", i, maxStepDelay.Milliseconds())
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("step %d: stopped by the kill switch", i)
		case <-time.After(d):
		}
		if s.Mouse == "" && s.Text == "" && s.Key == "" {
			continue // a pure delay
		}
		if err := runStep(s); err != nil {
			return fmt.Errorf("step %d: %w", i, err)
		}
	}
	return nil
}

func runStep(a inputArgs) error {
	if a.Window != 0 && a.Mouse != "" {
		w, err := findWindow(a.Window)
		if err != nil {
			return err
		}
		// window pixels -> fractions of the primary display, as injection takes them
		pb := screenshot.GetDisplayBounds(0)
		a.X = (float64(w.X) + a.X - float64(pb.Min.X)) / float64(pb.Dx())
		a.Y = (float64(w.Y) + a.Y - float64(pb.Min.Y)) / float64(pb.Dy())
		// ponytail: primary display only; windows on other displays need virtual-desktop injection
	}
	var err error
	if a.Mouse != "" {
		err = mouseInput(a)
	}
	if err == nil && (a.Text != "" || a.Key != "" || a.Mouse == "") {
		err = sendInput(a)
	}
	return err
}
