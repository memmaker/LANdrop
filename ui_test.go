package main

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"testing"
)

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

// TestAreaColors: dominant colour, shares, colour match and change detection.
func TestAreaColors(t *testing.T) {
	teal, white := color.RGBA{0, 128, 128, 255}, color.RGBA{255, 255, 255, 255}
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	fill(img, img.Bounds(), white)
	fill(img, image.Rect(0, 0, 10, 7), teal)
	c := colorsOf(img)
	if c.Dominant.Color != "#008080" || c.Dominant.Share != 0.7 || len(c.Top) != 2 {
		t.Fatalf("colours: %+v", c)
	}
	target, err := rgbHex("#00807a").rgba()
	if err != nil {
		t.Fatal(err)
	}
	if s := shareNear(img, target, defaultTolerance); s != 0.7 {
		t.Fatalf("share near teal: %v", s)
	}
	if _, err := rgbHex("teal").rgba(); err == nil {
		t.Fatal("colour name accepted")
	}
	before := image.NewRGBA(img.Bounds())
	copy(before.Pix, img.Pix)
	fill(img, image.Rect(0, 0, 10, 1), white)
	if s := changedShare(before, img); s != 0.1 {
		t.Fatalf("changed share: %v", s)
	}
}

func TestInputScriptChecks(t *testing.T) {
	if _, err := runInput(inputScript{Steps: []inputStep{{DelayMs: -1}}}); err == nil {
		t.Fatal("negative delay accepted")
	}
	if _, err := runInput(inputScript{Steps: []inputStep{{Mouse: "wiggle"}}}); err == nil {
		t.Fatal("bad mouse accepted")
	}
	if _, err := runInput(inputScript{Steps: []inputStep{{DelayMs: 1}}}); err != nil {
		t.Fatal(err) // a pure delay sends nothing
	}
}

// TestLiveUI runs against the real desktop; LANDROP_LIVE_CAPTURE=1 enables it.
func TestLiveUI(t *testing.T) {
	if os.Getenv("LANDROP_LIVE_CAPTURE") == "" {
		t.Skip("set LANDROP_LIVE_CAPTURE=1")
	}
	ws, err := listWindows()
	if err != nil || len(ws) == 0 {
		t.Fatalf("windows: %v %d", err, len(ws))
	}
	var w windowInfo
	for _, x := range ws {
		if x.State == winVisible && x.W > 50 && x.H > 50 {
			w = x
			break
		}
	}
	t.Logf("window %+v (of %d)", w, len(ws))
	sel := &windowSel{ID: w.ID}
	pngs, err := captureShots(screenshotArgs{areaArgs: areaArgs{Window: sel, Rect: &pxRect{X: 0, Y: 0, W: 40, H: 20}}, Zoom: 2})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(pngs[0]))
	if err != nil || cfg.Width != 80 || cfg.Height != 40 {
		t.Fatalf("zoomed sub-area: %v %+v", err, cfg)
	}
	img, _, err := areaArgs{Window: sel}.capture()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("colours %+v", colorsOf(img))
	txt, err := runReadText(readTextArgs{areaArgs: areaArgs{Window: sel}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text %q, %d lines", txt.Text, len(txt.Lines))
	if ww, err := runWaitWindow(waitWindowArgs{Window: windowSel{ID: w.ID}, Until: windowAppears, Timeout: 1}); err != nil || !ww.Met {
		t.Fatalf("wait_window appears: %v %+v", err, ww)
	}
	r, err := runWait(waitArgs{areaArgs: areaArgs{Window: sel}, Until: waitChange, Share: 1, Timeout: 1})
	if err != nil || r.Met {
		t.Fatalf("wait should time out: %v %+v", err, r)
	}
}
