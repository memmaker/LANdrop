package main

import (
	"cmp"
	"image"
	"strings"
)

// ocrBox is a recognised word or line: its text and where it is, in screen
// pixels (macOS points) from the top-left of the window or display.
type ocrBox struct {
	Text string `json:"text"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
	W    int    `json:"w"`
	H    int    `json:"h"`
}

type ocrLine struct {
	ocrBox
	Words []ocrBox `json:"words"`
}

type readTextArgs struct {
	areaArgs
	Zoom float64 `json:"zoom,omitempty" jsonschema:"enlarge the area before recognising, e.g. 2 or 3 for small UI text; up to 8; default 2. Positions stay in unscaled pixels"`
}

type textResult struct {
	Text  string    `json:"text"` // all lines, joined by newlines
	Lines []ocrLine `json:"lines"`
}

const defaultOCRZoom = 2

// rawBox is a box in the recogniser's image pixels.
type rawBox struct {
	Text       string
	X, Y, W, H float64
}

type rawLine struct {
	Text  string
	Words []rawBox
}

func runReadText(a readTextArgs) (textResult, error) {
	img, _, err := a.capture()
	if err != nil {
		return textResult{}, err
	}
	return readImage(img, a.Rect, a.Zoom)
}

// readImage recognises the text in img, an area captured with rect.
func readImage(img *image.RGBA, rect *pxRect, zoom float64) (textResult, error) {
	z := cmp.Or(zoom, defaultOCRZoom)
	var err error
	if img, err = zoomRGBA(img, z); err != nil {
		return textResult{}, err
	}
	raw, err := ocrImage(img)
	if err != nil {
		return textResult{}, err
	}
	var off image.Point // the area's origin inside its window or display
	if rect != nil {
		off = image.Pt(max(0, rect.X), max(0, rect.Y))
	}
	box := func(t string, x, y, w, h float64) ocrBox {
		return ocrBox{Text: t, X: off.X + int(x/z), Y: off.Y + int(y/z), W: int(w/z + 0.5), H: int(h/z + 0.5)}
	}
	res := textResult{Lines: []ocrLine{}}
	var texts []string
	for _, l := range raw {
		line := ocrLine{Words: []ocrBox{}}
		var u image.Rectangle
		for _, w := range l.Words {
			b := box(w.Text, w.X, w.Y, w.W, w.H)
			line.Words = append(line.Words, b)
			u = u.Union(image.Rect(b.X, b.Y, b.X+b.W, b.Y+b.H))
		}
		line.ocrBox = ocrBox{Text: l.Text, X: u.Min.X, Y: u.Min.Y, W: u.Dx(), H: u.Dy()}
		res.Lines = append(res.Lines, line)
		texts = append(texts, l.Text)
	}
	res.Text = strings.Join(texts, "\n")
	return res, nil
}

// hasText reports whether text occurs in the area, ignoring case.
func (r textResult) hasText(text string) bool {
	return strings.Contains(strings.ToLower(r.Text), strings.ToLower(text))
}
