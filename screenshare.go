// Screen sharing with full control, like VNC: the viewer opens a "screen"
// control request (same toggle + passphrase gate as every remote op), then the
// connection carries changed screen tiles one way and input events the other.
//
// Host -> viewer: tiles. A tile is a tileHdr then N bytes of JPEG. Only tiles
// that changed since the previous frame are sent (idea from
// github.com/wangke0809/GiaoScreenSharing, but over TCP with an exact diff, so
// nothing is ever lost and no periodic full refresh is needed). A header with
// N == 0 ends the frame. TCP backpressure paces capture to the link speed.
//
// Viewer -> host: one JSON remoteEvent per line. Mouse positions are
// normalized to 0..1 over the shared display, so neither side cares about the
// other's resolution, DPI or Retina scale.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"io"
	"net"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	"github.com/kbinani/screenshot"
)

const (
	shareDisplay  = 0 // ponytail: primary display only; add a display picker when someone has two screens to share
	tileSize      = 128
	tileQuality   = 70
	frameInterval = time.Second / 30
	maxTileBytes  = 16 << 20
	frameTimeout  = 10 * time.Second // a viewer that takes longer per frame is gone
)

type tileHdr struct {
	W, H uint16 // whole frame size in pixels
	X, Y uint16 // tile origin
	N    uint32 // JPEG length; 0 = end of frame
}

type evKind string

const (
	evMove    evKind = "move"
	evDown    evKind = "down"
	evUp      evKind = "up"
	evScroll  evKind = "scroll"
	evKeyDown evKind = "keydown"
	evKeyUp   evKind = "keyup"
)

type mouseButton int

const (
	btnLeft mouseButton = iota
	btnRight
	btnMiddle
)

type remoteEvent struct {
	Kind   evKind       `json:"k"`
	X      float64      `json:"x,omitempty"` // 0..1 across the display
	Y      float64      `json:"y,omitempty"`
	Button mouseButton  `json:"b,omitempty"`
	DX     float32      `json:"dx,omitempty"` // scroll, in Fyne scroll units
	DY     float32      `json:"dy,omitempty"`
	Key    fyne.KeyName `json:"key,omitempty"` // physical key, US layout names
}

// ---- host ----

// serveScreen runs one sharing session on c until the viewer leaves, remote
// control is switched off, or the kill switch fires. The OK reply is already sent.
func serveScreen(c net.Conn, r *bufio.Reader, from string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer unregisterJob(registerJob(cancel, jobInfo{From: from, Line: "screen sharing", Started: time.Now()}))
	go func() { <-ctx.Done(); c.Close() }()

	if err := inputPermission(); err != nil {
		appendLog("screen sharing: " + err.Error())
	}
	go func() {
		defer cancel()
		var inj injector
		dec := json.NewDecoder(r)
		for {
			var e remoteEvent
			if err := dec.Decode(&e); err != nil {
				return
			}
			if err := inj.inject(e); err != nil {
				appendLog("screen sharing input: " + err.Error())
			}
		}
	}()

	err := streamScreen(ctx, c)
	if ctx.Err() == nil && err != nil {
		appendLog("screen sharing with " + from + " ended: " + err.Error())
		return
	}
	appendLog("screen sharing with " + from + " ended")
}

func streamScreen(ctx context.Context, c net.Conn) error {
	w := bufio.NewWriterSize(c, 1<<20)
	var prev *image.RGBA
	var jb bytes.Buffer
	for ctx.Err() == nil && remoteAllowed() {
		start := time.Now()
		img, err := screenshot.CaptureDisplay(shareDisplay)
		if err != nil {
			return err
		}
		b := img.Rect
		if prev != nil && prev.Rect != b {
			prev = nil // resolution changed: resend everything
		}
		c.SetWriteDeadline(time.Now().Add(frameTimeout))
		for y := b.Min.Y; y < b.Max.Y; y += tileSize {
			for x := b.Min.X; x < b.Max.X; x += tileSize {
				t := image.Rect(x, y, x+tileSize, y+tileSize).Intersect(b)
				if prev != nil && sameTile(img, prev, t) {
					continue
				}
				jb.Reset()
				if err := jpeg.Encode(&jb, img.SubImage(t), &jpeg.Options{Quality: tileQuality}); err != nil {
					return err
				}
				h := tileHdr{uint16(b.Dx()), uint16(b.Dy()), uint16(x - b.Min.X), uint16(y - b.Min.Y), uint32(jb.Len())}
				if err := binary.Write(w, binary.BigEndian, h); err != nil {
					return err
				}
				if _, err := w.Write(jb.Bytes()); err != nil {
					return err
				}
			}
		}
		if err := binary.Write(w, binary.BigEndian, tileHdr{W: uint16(b.Dx()), H: uint16(b.Dy())}); err != nil {
			return err
		}
		if err := w.Flush(); err != nil {
			return err
		}
		prev = img
		time.Sleep(frameInterval - time.Since(start)) // negative = no sleep
	}
	return nil
}

func sameTile(a, b *image.RGBA, t image.Rectangle) bool {
	for y := t.Min.Y; y < t.Max.Y; y++ {
		if !bytes.Equal(a.Pix[a.PixOffset(t.Min.X, y):a.PixOffset(t.Max.X, y)], b.Pix[b.PixOffset(t.Min.X, y):b.PixOffset(t.Max.X, y)]) {
			return false
		}
	}
	return true
}

// ---- viewer ----

// openScreen connects to p's screen and shows it in a new window with full
// mouse and keyboard control.
func openScreen(p *peer) {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		appendLog("screen sharing: " + err.Error())
		return
	}
	if err := json.NewEncoder(c).Encode(header{Type: "control", From: myName(), Op: "screen", Pass: remotePass()}); err != nil {
		c.Close()
		appendLog("screen sharing: " + err.Error())
		return
	}
	dec := json.NewDecoder(c)
	var resp ctrlResp
	if err := dec.Decode(&resp); err != nil || !resp.OK {
		c.Close()
		if err == nil {
			err = fmt.Errorf("%s", resp.Err)
		}
		appendLog("screen sharing with " + p.Name + ": " + err.Error())
		return
	}
	appendLog("screen sharing with " + p.Name + " started")

	events := make(chan remoteEvent, 1024)
	s := &remoteScreen{events: events}
	s.img = &canvas.Image{FillMode: canvas.ImageFillContain}
	s.ExtendBaseWidget(s)
	var w fyne.Window
	fyne.DoAndWait(func() {
		w = fyne.CurrentApp().NewWindow("Screen - " + p.Name)
		w.SetContent(s)
		w.Resize(fyne.NewSize(1280, 800))
		if dc, ok := w.Canvas().(desktop.Canvas); ok {
			dc.SetOnKeyDown(func(k *fyne.KeyEvent) { s.send(remoteEvent{Kind: evKeyDown, Key: k.Name}) })
			dc.SetOnKeyUp(func(k *fyne.KeyEvent) { s.send(remoteEvent{Kind: evKeyUp, Key: k.Name}) })
		}
		w.SetOnClosed(func() { c.Close() })
		w.Show()
	})
	go func() { // event writer, so a slow link never blocks the UI thread
		enc := json.NewEncoder(c)
		for e := range events {
			if enc.Encode(e) != nil {
				c.Close()
				return
			}
		}
	}()
	err = s.receive(io.MultiReader(dec.Buffered(), c))
	c.Close()
	close(events)
	appendLog("screen sharing with " + p.Name + " ended: " + err.Error())
	fyne.Do(w.Close)
}

type remoteScreen struct {
	widget.BaseWidget
	img     *canvas.Image
	frame   *image.RGBA // UI thread only
	events  chan remoteEvent
	pressed bool // a button is down; DragEnd may arrive instead of MouseUp
	button  mouseButton
	x, y    float64 // last pointer position sent
}

func (s *remoteScreen) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(s.img) }

type tile struct {
	at  image.Point
	img image.Image
}

// receive decodes tiles off the UI thread and paints each finished frame on it.
func (s *remoteScreen) receive(r io.Reader) error {
	var pending []tile
	buf := make([]byte, 0, 1<<16)
	for {
		var h tileHdr
		if err := binary.Read(r, binary.BigEndian, &h); err != nil {
			return err
		}
		if h.N == 0 {
			batch, size := pending, image.Pt(int(h.W), int(h.H))
			pending = nil
			fyne.DoAndWait(func() { s.paint(size, batch) })
			continue
		}
		if h.N > maxTileBytes {
			return fmt.Errorf("tile of %d bytes", h.N)
		}
		buf = buf[:0]
		buf = append(buf, make([]byte, h.N)...)
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		img, err := jpeg.Decode(bytes.NewReader(buf))
		if err != nil {
			return err
		}
		pending = append(pending, tile{image.Pt(int(h.X), int(h.Y)), img})
	}
}

func (s *remoteScreen) paint(size image.Point, tiles []tile) {
	if s.frame == nil || s.frame.Rect.Size() != size {
		s.frame = image.NewRGBA(image.Rectangle{Max: size})
		s.img.Image = s.frame
	}
	for _, t := range tiles {
		draw.Draw(s.frame, t.img.Bounds().Sub(t.img.Bounds().Min).Add(t.at), t.img, t.img.Bounds().Min, draw.Src)
	}
	s.img.Refresh()
}

func (s *remoteScreen) send(e remoteEvent) { s.events <- e }

// norm maps a widget position to 0..1 over the remote display, undoing the
// letterboxing of ImageFillContain.
func (s *remoteScreen) norm(p fyne.Position) (float64, float64, bool) {
	if s.frame == nil {
		return 0, 0, false
	}
	fw, fh := float64(s.frame.Rect.Dx()), float64(s.frame.Rect.Dy())
	sz := s.Size()
	scale := min(float64(sz.Width)/fw, float64(sz.Height)/fh)
	ox, oy := (float64(sz.Width)-fw*scale)/2, (float64(sz.Height)-fh*scale)/2
	x, y := (float64(p.X)-ox)/(fw*scale), (float64(p.Y)-oy)/(fh*scale)
	return min(max(x, 0), 1), min(max(y, 0), 1), true
}

func (s *remoteScreen) mouse(k evKind, p fyne.Position, b mouseButton) {
	if x, y, ok := s.norm(p); ok {
		s.x, s.y = x, y
		s.send(remoteEvent{Kind: k, X: x, Y: y, Button: b})
	}
}

var fyneButton = map[desktop.MouseButton]mouseButton{
	desktop.MouseButtonPrimary:   btnLeft,
	desktop.MouseButtonSecondary: btnRight,
	desktop.MouseButtonTertiary:  btnMiddle,
}

func (s *remoteScreen) MouseIn(e *desktop.MouseEvent)    { s.mouse(evMove, e.Position, 0) }
func (s *remoteScreen) MouseMoved(e *desktop.MouseEvent) { s.mouse(evMove, e.Position, 0) }
func (s *remoteScreen) MouseOut()                        {}
func (s *remoteScreen) Dragged(e *fyne.DragEvent)        { s.mouse(evMove, e.Position, 0) }
func (s *remoteScreen) DragEnd() {
	if s.pressed {
		s.pressed = false
		s.send(remoteEvent{Kind: evUp, X: s.x, Y: s.y, Button: s.button})
	}
}

func (s *remoteScreen) MouseDown(e *desktop.MouseEvent) {
	s.pressed, s.button = true, fyneButton[e.Button]
	s.mouse(evDown, e.Position, s.button)
}

func (s *remoteScreen) MouseUp(e *desktop.MouseEvent) {
	if s.pressed {
		s.pressed = false
		s.mouse(evUp, e.Position, s.button)
	}
}

func (s *remoteScreen) Scrolled(e *fyne.ScrollEvent) {
	s.send(remoteEvent{Kind: evScroll, DX: e.Scrolled.DX, DY: e.Scrolled.DY})
}
