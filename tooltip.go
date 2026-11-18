package main

import (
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

// sampleTip sets the tooltip's size: the longest address plus a free-space line.
const sampleTip = "fe80::ffff:ffff:ffff:ffff%wlan0\n999.9 GB free"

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
	tipBox = container.NewStack(bg, fixedLabel(tipText, sampleTip))
	tipBox.Resize(tipBox.MinSize())
	tipBox.Hide()
	return container.NewStack(content, container.NewWithoutLayout(tipBox))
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
	tipPeer = p.ID
	tipText.SetText(p.Addr + "\n…")
	tipBox.Move(e.AbsolutePosition.AddXY(theme.Padding()*3, theme.Padding()*3))
	tipBox.Show()
	go func() {
		line := ""
		if free, err := peerFree(p); err != nil {
			line = "free space: " + err.Error()
		} else {
			line = humanBytes(float64(free)) + " free"
		}
		fyne.Do(func() {
			if tipPeer == p.ID { // still hovering this peer
				tipText.SetText(p.Addr + "\n" + line)
			}
		})
	}()
}

func (r *peerRow) MouseMoved(e *desktop.MouseEvent) {
	tipBox.Move(e.AbsolutePosition.AddXY(theme.Padding()*3, theme.Padding()*3))
}

func (r *peerRow) MouseOut() {
	tipPeer = ""
	tipBox.Hide()
}
