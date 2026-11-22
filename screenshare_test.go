package main

import (
	"image"
	"testing"

	"fyne.io/fyne/v2"
)

func TestSameTile(t *testing.T) {
	a, b := image.NewRGBA(image.Rect(0, 0, 300, 200)), image.NewRGBA(image.Rect(0, 0, 300, 200))
	tl := image.Rect(128, 128, 256, 200)
	if !sameTile(a, b, tl) {
		t.Fatal("equal tiles differ")
	}
	b.Pix[b.PixOffset(255, 199)] = 1 // last pixel of the tile
	if sameTile(a, b, tl) {
		t.Fatal("change in the tile's last pixel missed")
	}
	if !sameTile(a, b, image.Rect(0, 0, 128, 128)) {
		t.Fatal("change outside the tile counted")
	}
}

func TestNormLetterbox(t *testing.T) {
	s := &remoteScreen{frame: image.NewRGBA(image.Rect(0, 0, 200, 100))}
	s.Resize(fyne.NewSize(200, 200)) // image 200x100 centred: rows 50..150
	for _, c := range []struct{ px, py, x, y float64 }{{0, 50, 0, 0}, {100, 100, 0.5, 0.5}, {200, 150, 1, 1}, {100, 0, 0.5, 0}} {
		x, y, _ := s.norm(fyne.NewPos(float32(c.px), float32(c.py)))
		if x != c.x || y != c.y {
			t.Errorf("norm(%v,%v) = %v,%v want %v,%v", c.px, c.py, x, y, c.x, c.y)
		}
	}
}

func TestTileRoundTrip(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	for i := range img.Pix {
		img.Pix[i] = 0xFF // flat white: few colours
	}
	for y := 128; y < 200; y++ { // noise in tile (128,128): many colours
		for x := 128; x < 256; x++ {
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2] = byte(x*7+y), byte(x*y), byte(y*13)
		}
	}
	flat, noisy := tileRect(256, 128, 300, 200), tileRect(128, 128, 300, 200)
	for _, c := range []struct {
		r    image.Rectangle
		want codec
	}{{flat, codecFlate}, {noisy, codecJPEG}} {
		e := encodeTile(img, c.r)
		if e.err != nil || e.codec != c.want {
			t.Fatalf("tile %v: codec %d err %v, want codec %d", c.r, e.codec, e.err, c.want)
		}
		got, err := decodeTile(tileHdr{W: 300, H: 200, X: uint16(c.r.Min.X), Y: uint16(c.r.Min.Y), Codec: e.codec}, e.data)
		if err != nil {
			t.Fatal(err)
		}
		if got.Bounds().Size() != c.r.Size() {
			t.Fatalf("tile %v decoded to %v", c.r, got.Bounds())
		}
		if c.want == codecFlate && !sameTile(img, got.(*image.RGBA), c.r) {
			t.Fatal("lossless tile changed in transit")
		}
	}
}

func TestChangedTiles(t *testing.T) {
	img, prev := image.NewRGBA(image.Rect(0, 0, 300, 200)), image.NewRGBA(image.Rect(0, 0, 300, 200))
	img.Pix[img.PixOffset(130, 10)] = 1                     // real change in tile (128,0)
	dirty := []image.Rectangle{image.Rect(120, 5, 140, 20)} // touches tiles (0,0) and (128,0)
	got := changedTiles(img, prev, dirty)
	if len(got) != 1 || got[0].Min != image.Pt(128, 0) {
		t.Fatalf("changed tiles %v, want only (128,0)", got)
	}
	if n := len(changedTiles(img, nil, nil)); n != 6 {
		t.Fatalf("first frame sends %d tiles, want all 6", n)
	}
	if n := len(changedTiles(img, prev, []image.Rectangle{})); n != 0 {
		t.Fatalf("empty damage sent %d tiles", n)
	}
}
