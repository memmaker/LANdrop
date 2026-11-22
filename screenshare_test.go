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
