package main

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Fyne has no tooltips. Ours is one box on a layer stacked over the window's
// content; the layer holds nothing that takes mouse events, so the window
// below works as before.

var (
	tipText = widget.NewLabel("")
	tipBox  *fyne.Container
	tipPeer string // ID of the peer the tooltip is about; "" while hidden
)

// withTooltips returns content with the tooltip layer over it.
func withTooltips(content fyne.CanvasObject) fyne.CanvasObject {
	// ponytail: colours are read once; a theme switch while running keeps the old ones.
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameOverlayBackground))
	bg.StrokeColor, bg.StrokeWidth, bg.CornerRadius = theme.Color(theme.ColorNameSeparator), 1, theme.InputRadiusSize()
	tipBox = container.NewStack(bg, tipText)
	tipBox.Hide()
	return container.NewStack(content, container.NewWithoutLayout(tipBox))
}

// tipDelay is how long the pointer must rest on something before its tooltip
// appears.
const tipDelay = 700 * time.Millisecond

// tipGen counts tooltip requests; a delayed show only happens if no newer
// request or hide came in meanwhile. Touched on the UI goroutine only.
var (
	tipGen  int
	tipAt   fyne.Position // last pointer position, followed while waiting
	tipNext string        // text the waiting tooltip will show
)

// showTip shows text in the tooltip next to the pointer after tipDelay.
func showTip(text string, at fyne.Position) {
	tipGen++
	gen := tipGen
	tipAt, tipNext = at, text
	time.AfterFunc(tipDelay, func() {
		fyne.Do(func() {
			if gen != tipGen {
				return
			}
			setTip(tipNext)
			moveTip(tipAt)
			tipBox.Show()
		})
	})
}

// setTip changes the text of the shown tooltip: one line as wide as the text,
// wrapped where it is wider than the window.
func setTip(text string) {
	tipText.Wrapping = fyne.TextWrapOff
	tipText.SetText(text)
	w := tipBox.MinSize().Width
	if c := fyne.CurrentApp().Driver().CanvasForObject(tipBox); c != nil && w > c.Size().Width {
		w = c.Size().Width
		tipText.Wrapping = fyne.TextWrapBreak
	}
	tipBox.Resize(fyne.NewSize(w, tipBox.MinSize().Height))
	tipText.Resize(fyne.NewSize(w, 0)) // wrapped height follows the width
	tipBox.Resize(fyne.NewSize(w, tipBox.MinSize().Height))
}

// moveTip puts the tooltip below-right of the pointer, kept inside the window:
// shifted left at the right edge, above the pointer at the bottom.
func moveTip(at fyne.Position) {
	off := theme.Padding() * 3
	p := at.AddXY(off, off)
	if c := fyne.CurrentApp().Driver().CanvasForObject(tipBox); c != nil {
		s, b := c.Size(), tipBox.Size()
		p.X = max(0, min(p.X, s.Width-b.Width))
		if p.Y+b.Height > s.Height {
			p.Y = max(0, at.Y-off-b.Height)
		}
	}
	tipAt = at
	tipBox.Move(p)
}

// updateTip changes the tooltip's text, whether shown or still waiting.
func updateTip(text string) {
	tipNext = text
	if tipBox.Visible() {
		setTip(text)
	}
}

func hideTip() {
	tipGen++
	tipPeer = ""
	tipBox.Hide()
}

// peerRow is a peer's line in the peer list. Hovering it shows the tooltip with
// the peer's address and its free disk space, asked from the peer at that moment.
type peerRow struct {
	widget.Label
	id string // peer ID
}

func newPeerRow() *peerRow {
	r := &peerRow{}
	r.Truncation = fyne.TextTruncateEllipsis
	r.ExtendBaseWidget(r)
	return r
}

func (r *peerRow) MouseIn(e *desktop.MouseEvent) {
	mu.Lock()
	p := peers[r.id]
	mu.Unlock()
	if p == nil {
		return
	}
	showTip(p.Addr+" ("+p.Link.String()+")\n…", e.AbsolutePosition)
	tipPeer = p.ID
	go func() {
		line := ""
		if free, err := peerFree(p); err != nil {
			line = "free space: " + err.Error()
		} else {
			line = humanBytes(float64(free)) + " free"
		}
		fyne.Do(func() {
			if tipPeer == p.ID { // still hovering this peer
				updateTip(p.Addr + " (" + p.Link.String() + ")\n" + line)
			}
		})
	}()
}

func (r *peerRow) MouseMoved(e *desktop.MouseEvent) {
	moveTip(e.AbsolutePosition)
}

func (r *peerRow) MouseOut() { hideTip() }
