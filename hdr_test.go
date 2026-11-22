package main

import "testing"

func TestHDRToSDR(t *testing.T) {
	const one, half = 0x3C00, 0x3800 // 1.0, 0.5 as half floats
	if f := halfToFloat(one); f != 1 {
		t.Fatalf("half 1.0 = %v", f)
	}
	tm := newHDRToSDR(2.5) // SDR white at 200 nits
	for _, c := range []struct {
		h    uint16
		want uint8
	}{
		{0, 0}, {0x8000 | one, 0}, // zero, negative
		{0x4100, 255}, // 2.5 = SDR white
		{0x4800, 255}, // 8.0, brighter than white: clips
		{one, 170},    // 1.0 / 2.5 = 0.4 linear -> sRGB 0.665
		{half, 124},   // 0.2 linear -> sRGB 0.4845 = 123.5
	} {
		if got := tm.lut[c.h]; got != c.want {
			t.Errorf("half %#04x -> %d, want %d", c.h, got, c.want)
		}
	}
}
