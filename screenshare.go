// Screen sharing with full control, like VNC: the viewer opens a "screen"
// control request (same toggle + passphrase gate as every remote op), then the
// connection carries changed screen tiles one way and input events the other.
//
// Host -> viewer: messages, each a tileHdr then N payload bytes. Per frame, only
// the tiles that changed are sent (TurboVNC/Tight model): the OS capture API
// reports dirty rectangles (ScreenCaptureKit, DXGI Desktop Duplication), an
// exact byte diff drops tiles that did not really change, and each remaining
// tile is encoded lossless (flate) when it has few colours, as text and UI do,
// else as JPEG. Codec end closes a frame. TCP backpressure paces capture to
// the link speed and keeps no stale frames queued.
//
// Viewer -> host: one JSON remoteEvent per line. Mouse positions are
// normalized to 0..1 over the shared display, so neither side cares about the
// other's resolution, DPI or Retina scale. The remote cursor shape is sent on
// change and shown as the viewer's own pointer, so pointer motion has no lag.
package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

const (
	tileSize       = 128
	tileQuality    = 70
	flateMaxColors = 48 // a tile with at most this many colours goes lossless
	frameInterval  = time.Second / 30
	idleWait       = 100 * time.Millisecond // capture wait; also the cursor poll period
	maxTileBytes   = 16 << 20
	frameTimeout   = 10 * time.Second       // a viewer that takes longer per frame is gone
	clipPoll       = 500 * time.Millisecond // viewer clipboard poll period
)

type codec uint8

const (
	codecEnd    codec = iota // end of frame, N == 0
	codecJPEG                // JPEG of the tile
	codecFlate               // deflated RGBA rows of the tile
	codecCursor              // PNG of the cursor; X, Y = hot spot
	codecClip                // UTF-8 text the host copied
)

type tileHdr struct {
	W, H  uint16 // whole frame size in pixels
	X, Y  uint16 // tile origin (cursor: hot spot)
	Codec codec
	N     uint32 // payload length
}

// tileRect is the rectangle of the tile at (x, y) in a w x h frame.
func tileRect(x, y, w, h int) image.Rectangle {
	return image.Rect(x, y, x+tileSize, y+tileSize).Intersect(image.Rect(0, 0, w, h))
}

type evKind string

const (
	evMove    evKind = "move"
	evDown    evKind = "down"
	evUp      evKind = "up"
	evScroll  evKind = "scroll"
	evKeyDown evKind = "keydown"
	evKeyUp   evKind = "keyup"
	evClip    evKind = "clip" // viewer copied Text
)

type mouseButton int

const (
	btnLeft mouseButton = iota
	btnRight
	btnMiddle
)

type remoteEvent struct {
	Kind   evKind      `json:"k"`
	X      float64     `json:"x,omitempty"` // 0..1 across the display
	Y      float64     `json:"y,omitempty"`
	Button mouseButton `json:"b,omitempty"`
	DX     float32     `json:"dx,omitempty"` // scroll, in Fyne scroll units
	DY     float32     `json:"dy,omitempty"`
	Scan   pcScan      `json:"sc,omitempty"`   // physical key
	// desk: X, Y are fractions of the whole desktop (deskFraction), not of the
	// shared display. Agent input only, never on the wire.
	desk bool
	Text   string      `json:"text,omitempty"` // clipboard text
}

// clipSync shares the text clipboard during a screen session. Each side polls
// its own clipboard and sends changes. last is the text both sides have, so a
// received value is not echoed back. Only text; other content is not synced.
type clipSync struct {
	mu   sync.Mutex
	last string
}

func newClipSync() *clipSync { return &clipSync{last: readClipboard()} }

func readClipboard() (t string) {
	fyne.DoAndWait(func() { t = fyne.CurrentApp().Clipboard().Content() })
	return t
}

// changed returns the local clipboard text if it differs from what the other
// side has. Empty (nothing or non-text copied) never counts as a change.
func (c *clipSync) changed() (string, bool) {
	t := readClipboard()
	c.mu.Lock()
	defer c.mu.Unlock()
	if t == "" || t == c.last {
		return "", false
	}
	c.last = t
	return t, true
}

// set puts text from the other side on the local clipboard.
func (c *clipSync) set(t string) {
	c.mu.Lock()
	c.last = t
	c.mu.Unlock()
	fyne.DoAndWait(func() { fyne.CurrentApp().Clipboard().SetContent(t) })
}

// ---- host ----

// serveScreen runs one sharing session on c until the viewer leaves, allowed
// turns false (remote control off, for peers), or the kill switch fires. The OK reply is already sent.
func serveScreen(c net.Conn, r *bufio.Reader, from string, allowed func() bool) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer unregisterJob(registerJob(cancel, jobInfo{From: from, Line: "screen sharing", Started: time.Now()}))
	go func() { <-ctx.Done(); c.Close() }()

	if err := inputPermission(); err != nil {
		appendLog("screen sharing: " + err.Error())
	}
	clip := newClipSync()
	go func() {
		defer cancel()
		var inj injector
		dec := json.NewDecoder(r)
		n := 0
		for {
			var e remoteEvent
			if err := dec.Decode(&e); err != nil {
				appendLog(fmt.Sprintf("screen sharing input: %d events, stopped: %v", n, err))
				return
			}
			if n++; n == 1 {
				appendLog(fmt.Sprintf("screen sharing input: first event %+v", e))
			}
			if e.Kind == evClip {
				clip.set(e.Text)
				continue
			}
			if err := inj.inject(e); err != nil {
				appendLog("screen sharing input: " + err.Error())
			}
		}
	}()

	err := streamScreen(ctx, c, clip, allowed)
	if ctx.Err() == nil && err != nil {
		appendLog("screen sharing with " + from + " ended: " + err.Error())
		return
	}
	appendLog("screen sharing with " + from + " ended")
}

// cursorShape is the host's pointer image, premultiplied RGBA, and its hot spot.
type cursorShape struct {
	img *image.RGBA
	hot image.Point
}

func streamScreen(ctx context.Context, c net.Conn, clip *clipSync, allowed func() bool) error {
	cp, err := newCapturer()
	if err != nil {
		return err
	}
	defer cp.close()
	w := bufio.NewWriterSize(c, 1<<20)
	var prev *image.RGBA // what the viewer has
	var lastCursor []byte
	var lastPoll time.Time
	for ctx.Err() == nil && allowed() {
		start := time.Now()
		img, dirty, changed, err := cp.next(idleWait)
		if err != nil {
			return err
		}
		c.SetWriteDeadline(time.Now().Add(frameTimeout))
		sent := false
		if time.Since(lastPoll) >= idleWait {
			lastPoll = time.Now()
			if cur, ok := cp.cursor(); ok && !bytes.Equal(cur.img.Pix, lastCursor) {
				lastCursor = bytes.Clone(cur.img.Pix)
				var pb bytes.Buffer
				if err := png.Encode(&pb, cur.img); err != nil {
					return err
				}
				if err := writeMsg(w, tileHdr{X: uint16(cur.hot.X), Y: uint16(cur.hot.Y), Codec: codecCursor}, pb.Bytes()); err != nil {
					return err
				}
				sent = true
			}
			if t, ok := clip.changed(); ok {
				if len(t) > maxTileBytes {
					appendLog("screen sharing: clipboard too large to share")
				} else if err := writeMsg(w, tileHdr{Codec: codecClip}, []byte(t)); err != nil {
					return err
				}
				sent = true
			}
		}
		if changed {
			b := img.Rect
			if prev == nil || prev.Rect != b {
				prev, dirty = nil, nil // first frame or new resolution: send everything
			}
			tiles := changedTiles(img, prev, dirty)
			for _, t := range encodeTiles(img, tiles) {
				if t.err != nil {
					return t.err
				}
				if err := writeMsg(w, tileHdr{uint16(b.Dx()), uint16(b.Dy()), uint16(t.at.X), uint16(t.at.Y), t.codec, uint32(len(t.data))}, t.data); err != nil {
					return err
				}
			}
			if prev == nil {
				appendLog(fmt.Sprintf("screen sharing: first frame %dx%d, %d tiles", b.Dx(), b.Dy(), len(tiles)))
				prev = image.NewRGBA(b)
			}
			for _, t := range tiles {
				draw.Draw(prev, t, img, t.Min, draw.Src)
			}
			if err := writeMsg(w, tileHdr{W: uint16(b.Dx()), H: uint16(b.Dy()), Codec: codecEnd}, nil); err != nil {
				return err
			}
			sent = true
		}
		if sent {
			if err := w.Flush(); err != nil {
				return err
			}
		}
		if changed {
			time.Sleep(frameInterval - time.Since(start)) // negative = no sleep
		}
	}
	return nil
}

func writeMsg(w io.Writer, h tileHdr, payload []byte) error {
	h.N = uint32(len(payload))
	if err := binary.Write(w, binary.BigEndian, h); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// changedTiles lists the tiles touched by dirty (nil = everything) whose
// pixels differ from prev (nil = viewer has nothing yet).
func changedTiles(img, prev *image.RGBA, dirty []image.Rectangle) []image.Rectangle {
	b := img.Rect
	touched := map[image.Point]bool{}
	if dirty == nil {
		dirty = []image.Rectangle{b}
	}
	for _, d := range dirty {
		d = d.Intersect(b)
		for y := d.Min.Y / tileSize * tileSize; y < d.Max.Y; y += tileSize {
			for x := d.Min.X / tileSize * tileSize; x < d.Max.X; x += tileSize {
				touched[image.Pt(x, y)] = true
			}
		}
	}
	var out []image.Rectangle
	for y := 0; y < b.Dy(); y += tileSize { // row order, so a frame paints top-down
		for x := 0; x < b.Dx(); x += tileSize {
			t := tileRect(x, y, b.Dx(), b.Dy())
			if touched[t.Min] && (prev == nil || !sameTile(img, prev, t)) {
				out = append(out, t)
			}
		}
	}
	return out
}

type encTile struct {
	at    image.Point
	codec codec
	data  []byte
	err   error
}

// encodeTiles encodes tiles on all cores, keeping their order.
func encodeTiles(img *image.RGBA, tiles []image.Rectangle) []encTile {
	out := make([]encTile, len(tiles))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(runtime.NumCPU(), len(tiles)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				out[i] = encodeTile(img, tiles[i])
			}
		}()
	}
	for i := range tiles {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

func encodeTile(img *image.RGBA, t image.Rectangle) encTile {
	e := encTile{at: t.Min}
	var buf bytes.Buffer
	sub := img.SubImage(t).(*image.RGBA)
	if fewColors(sub) {
		e.codec = codecFlate
		fw, err := flate.NewWriter(&buf, flate.BestSpeed)
		if err != nil {
			e.err = err
			return e
		}
		for y := t.Min.Y; y < t.Max.Y; y++ {
			fw.Write(img.Pix[img.PixOffset(t.Min.X, y):img.PixOffset(t.Max.X, y)]) // bytes.Buffer writes cannot fail
		}
		e.err = fw.Close()
	} else {
		e.codec = codecJPEG
		e.err = jpeg.Encode(&buf, sub, &jpeg.Options{Quality: tileQuality})
	}
	e.data = buf.Bytes()
	return e
}

// fewColors reports whether t has at most flateMaxColors distinct colours.
func fewColors(t *image.RGBA) bool {
	var seen [flateMaxColors]uint32
	n, last := 0, uint32(0)
	for y := t.Rect.Min.Y; y < t.Rect.Max.Y; y++ {
		row := t.Pix[t.PixOffset(t.Rect.Min.X, y):t.PixOffset(t.Rect.Max.X, y)]
		px := unsafe.Slice((*uint32)(unsafe.Pointer(unsafe.SliceData(row))), len(row)/4)
	pixels:
		for _, p := range px {
			if n > 0 && p == last { // runs are the common case in UI and text
				continue
			}
			last = p
			for _, s := range seen[:n] {
				if s == p {
					continue pixels
				}
			}
			if n == flateMaxColors {
				return false
			}
			seen[n] = p
			n++
		}
	}
	return true
}

// copyBGRA copies rectangle r of a BGRA frame (row pitch in bytes) into dst,
// swapping to RGBA and forcing opaque alpha. Capturers share it.
func copyBGRA(dst *image.RGBA, src []byte, pitch int, r image.Rectangle) {
	r = r.Intersect(dst.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		s := src[y*pitch+r.Min.X*4 : y*pitch+r.Max.X*4]
		d := dst.Pix[dst.PixOffset(r.Min.X, y):dst.PixOffset(r.Max.X, y)]
		for i := 0; i < len(s); i += 4 {
			d[i], d[i+1], d[i+2], d[i+3] = s[i+2], s[i+1], s[i], 0xFF
		}
	}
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
// mouse and keyboard control. A nil p is this machine: the session runs in
// process over a pipe, so it bypasses the remote-control gate and passphrase.
func openScreen(p *peer) {
	var c net.Conn
	var dec *json.Decoder
	if p == nil {
		p = &peer{beacon: beacon{Name: myName()}}
		var host net.Conn
		c, host = net.Pipe()
		go serveScreen(host, bufio.NewReader(host), p.Name, func() bool { return true }) // local: no remote-control gate
		dec = json.NewDecoder(c)
	} else {
		var err error
		if c, dec, err = dialScreen(p); err != nil {
			appendLog("screen sharing with " + p.Name + ": " + err.Error())
			return
		}
	}
	appendLog("screen sharing with " + p.Name + " started")

	events, done := make(chan remoteEvent, 1024), make(chan struct{})
	s := &remoteScreen{events: events, done: done, clip: newClipSync()}
	s.img = &canvas.Image{FillMode: canvas.ImageFillContain, ScaleMode: canvas.ImageScaleFastest} // GPU scales; Smooth rescales every frame on the CPU
	s.ExtendBaseWidget(s)
	var w fyne.Window
	fyne.DoAndWait(func() {
		w = fyne.CurrentApp().NewWindow("Screen - " + p.Name)
		w.SetContent(s)
		w.Resize(fyne.NewSize(1280, 800))
		if dc, ok := w.Canvas().(desktop.Canvas); ok {
			dc.SetOnKeyDown(func(k *fyne.KeyEvent) { s.key(evKeyDown, k) })
			dc.SetOnKeyUp(func(k *fyne.KeyEvent) { s.key(evKeyUp, k) })
		}
		w.SetOnClosed(func() { c.Close() })
		w.Show()
	})
	go func() { // event writer, so a slow link never blocks the UI thread
		enc := json.NewEncoder(c)
		for {
			select {
			case e := <-events:
				if enc.Encode(e) != nil {
					c.Close()
					return
				}
			case <-done:
				return
			}
		}
	}()
	go func() { // clipboard poller
		t := time.NewTicker(clipPoll)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if text, ok := s.clip.changed(); ok {
					s.send(remoteEvent{Kind: evClip, Text: text})
				}
			case <-done:
				return
			}
		}
	}()
	err := s.receive(io.MultiReader(dec.Buffered(), c))
	c.Close()
	close(done)
	appendLog("screen sharing with " + p.Name + " ended: " + err.Error())
	fyne.Do(w.Close)
}

// dialScreen opens a screen session on p through its remote-control gate.
func dialScreen(p *peer) (net.Conn, *json.Decoder, error) {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		return nil, nil, err
	}
	if err := json.NewEncoder(c).Encode(header{Type: "control", From: myName(), Op: "screen", Pass: remotePass()}); err != nil {
		c.Close()
		return nil, nil, err
	}
	dec := json.NewDecoder(c)
	var resp ctrlResp
	if err := dec.Decode(&resp); err != nil || !resp.OK {
		c.Close()
		if err == nil {
			err = fmt.Errorf("%s", resp.Err)
		}
		return nil, nil, err
	}
	return c, dec, nil
}

type remoteScreen struct {
	widget.BaseWidget
	img     *canvas.Image
	frame   *image.RGBA // UI thread only
	events  chan remoteEvent
	done    chan struct{} // closed when the session ends
	clip    *clipSync
	cursor  desktop.Cursor // UI thread only; the host's pointer shape
	pressed bool           // a button is down; DragEnd may arrive instead of MouseUp
	button  mouseButton
	x, y    float64 // last pointer position sent
}

func (s *remoteScreen) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(s.img) }

func (s *remoteScreen) Cursor() desktop.Cursor {
	if s.cursor == nil {
		return desktop.DefaultCursor
	}
	return s.cursor
}

type remoteCursor struct {
	img image.Image
	hot image.Point
}

func (c *remoteCursor) Image() (image.Image, int, int) { return c.img, c.hot.X, c.hot.Y }

type tile struct {
	hdr  tileHdr
	data []byte
	img  image.Image
	err  error
}

// receive reads one frame's messages, decodes its tiles on all cores, and
// paints the frame on the UI thread.
func (s *remoteScreen) receive(r io.Reader) error {
	var pending []*tile
	for {
		var h tileHdr
		if err := binary.Read(r, binary.BigEndian, &h); err != nil {
			return err
		}
		if h.N > maxTileBytes {
			return fmt.Errorf("message of %d bytes", h.N)
		}
		data := make([]byte, h.N)
		if _, err := io.ReadFull(r, data); err != nil {
			return err
		}
		switch h.Codec {
		case codecJPEG, codecFlate:
			pending = append(pending, &tile{hdr: h, data: data})
		case codecCursor:
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				return err
			}
			cur := &remoteCursor{img, image.Pt(int(h.X), int(h.Y))}
			fyne.Do(func() { s.cursor = cur })
		case codecClip:
			s.clip.set(string(data))
		case codecEnd:
			var wg sync.WaitGroup
			for _, t := range pending {
				wg.Add(1)
				go func() { defer wg.Done(); t.img, t.err = decodeTile(t.hdr, t.data) }()
			}
			wg.Wait()
			for _, t := range pending {
				if t.err != nil {
					return t.err
				}
			}
			batch, size := pending, image.Pt(int(h.W), int(h.H))
			pending = nil
			fyne.DoAndWait(func() { s.paint(size, batch) })
		default:
			return fmt.Errorf("unknown codec %d", h.Codec)
		}
	}
}

func decodeTile(h tileHdr, data []byte) (image.Image, error) {
	if h.Codec == codecJPEG {
		return jpeg.Decode(bytes.NewReader(data))
	}
	t := tileRect(int(h.X), int(h.Y), int(h.W), int(h.H))
	img := image.NewRGBA(t)
	if _, err := io.ReadFull(flate.NewReader(bytes.NewReader(data)), img.Pix); err != nil {
		return nil, fmt.Errorf("flate tile at %v: %w", t.Min, err)
	}
	return img, nil
}

func (s *remoteScreen) paint(size image.Point, tiles []*tile) {
	if s.frame == nil || s.frame.Rect.Size() != size {
		s.frame = image.NewRGBA(image.Rectangle{Max: size})
		s.img.Image = s.frame
	}
	for _, t := range tiles {
		at := image.Pt(int(t.hdr.X), int(t.hdr.Y))
		b := t.img.Bounds()
		draw.Draw(s.frame, b.Sub(b.Min).Add(at), t.img, b.Min, draw.Src)
	}
	s.img.Refresh()
}

// key sends a key by its physical position, so the host's own layout and
// modifiers decide the character. Fyne's key names follow the viewer's layout
// and are empty for keys like ß, so they are not used.
func (s *remoteScreen) key(k evKind, e *fyne.KeyEvent) {
	if sc, ok := localToPC(e.Physical.ScanCode); ok {
		s.send(remoteEvent{Kind: k, Scan: sc})
	}
}

// send queues e for the host; after the session ends it is dropped.
func (s *remoteScreen) send(e remoteEvent) {
	select {
	case s.events <- e:
	case <-s.done:
	}
}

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
