package main

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
)

// Live check of the real OS capture; needs a display and the Screen Recording
// permission, so it runs only with LANDROP_LIVE_CAPTURE=1.
func TestLiveCapture(t *testing.T) {
	if os.Getenv("LANDROP_LIVE_CAPTURE") == "" {
		t.Skip("set LANDROP_LIVE_CAPTURE=1")
	}
	cp, err := newCapturer()
	if err != nil {
		t.Fatal(err)
	}
	defer cp.close()
	frames := 0
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		img, dirty, changed, err := cp.next(idleWait)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			continue
		}
		frames++
		for _, d := range dirty {
			if !d.In(img.Rect) {
				t.Errorf("dirty rect %v outside frame %v", d, img.Rect)
			}
		}
	}
	if frames == 0 {
		t.Fatal("no frame in 3 s")
	}
	// On macOS the cursor is read on the main run loop, which a test binary
	// does not run, so false is expected there; the app runs it.
	if cur, ok := cp.cursor(); ok {
		t.Logf("cursor %v hot %v", cur.img.Bounds(), cur.hot)
	} else {
		t.Log("cursor unavailable")
	}
}

// countConn counts bytes read from a connection.
type countConn struct {
	net.Conn
	n int
}

func (c *countConn) Read(b []byte) (int, error) { n, err := c.Conn.Read(b); c.n += n; return n, err }

// End to end on the real display: host stream into the viewer decoder.
func TestLiveStream(t *testing.T) {
	if os.Getenv("LANDROP_LIVE_CAPTURE") == "" {
		t.Skip("set LANDROP_LIVE_CAPTURE=1")
	}
	test.NewTempApp(t)
	mu.Lock()
	remoteOn = true
	mu.Unlock()
	host, view := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { streamScreen(ctx, host, newClipSync(), remoteAllowed); host.Close() }()
	s := &remoteScreen{img: &canvas.Image{}}
	cc := &countConn{Conn: view}
	err := s.receive(cc)
	if s.frame == nil {
		t.Fatalf("no frame painted: %v", err)
	}
	t.Logf("frame %v, %d KB in 3 s", s.frame.Rect, cc.n/1024)
}
