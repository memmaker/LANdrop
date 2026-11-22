package main

import (
	"encoding/binary"
	"image"
	"math"
)

// scRGBNits is the luminance of scRGB 1.0.
const scRGBNits = 80

// hdrToSDR converts scRGB half-float pixels (linear, Rec.709 primaries, 1.0 =
// 80 nits) to 8-bit sRGB the way Windows shows SDR content on an HDR display:
// the SDR white level maps to white, brighter values clip.
type hdrToSDR struct {
	white float32
	lut   [1 << 16]uint8 // half-float bits -> sRGB byte
}

func newHDRToSDR(white float32) *hdrToSDR {
	t := &hdrToSDR{white: white}
	for h := range t.lut {
		v := halfToFloat(uint16(h)) / white
		if !(v > 0) { // negative (out of gamut) and NaN
			continue
		}
		t.lut[h] = uint8(math.Round(float64(srgbEncode(min(v, 1)) * 255)))
	}
	return t
}

// copy converts rectangle r of src (8 bytes per pixel: R, G, B, A halfs,
// little endian) into dst.
func (t *hdrToSDR) copy(dst *image.RGBA, src []byte, pitch int, r image.Rectangle) {
	r = r.Intersect(dst.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		s := src[y*pitch+r.Min.X*8 : y*pitch+r.Max.X*8]
		d := dst.Pix[dst.PixOffset(r.Min.X, y):dst.PixOffset(r.Max.X, y)]
		for i, j := 0, 0; i < len(s); i, j = i+8, j+4 {
			d[j] = t.lut[binary.LittleEndian.Uint16(s[i:])]
			d[j+1] = t.lut[binary.LittleEndian.Uint16(s[i+2:])]
			d[j+2] = t.lut[binary.LittleEndian.Uint16(s[i+4:])]
			d[j+3] = 0xFF
		}
	}
}

func halfToFloat(h uint16) float32 {
	sign := float32(1)
	if h&0x8000 != 0 {
		sign = -1
	}
	exp, man := int(h>>10&0x1F), float64(h&0x3FF)
	switch exp {
	case 0:
		return sign * float32(math.Ldexp(man, -24))
	case 0x1F:
		if man != 0 {
			return float32(math.NaN())
		}
		return sign * float32(math.Inf(1))
	}
	return sign * float32(math.Ldexp(1+man/1024, exp-15))
}

// srgbEncode applies the sRGB transfer function to linear v in 0..1.
func srgbEncode(v float32) float32 {
	if v <= 0.0031308 {
		return 12.92 * v
	}
	return float32(1.055*math.Pow(float64(v), 1/2.4) - 0.055)
}
