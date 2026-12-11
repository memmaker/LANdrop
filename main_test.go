package main

import (
	"bytes"
	"fyne.io/fyne/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

// Round-trips a file over the wire protocol and checks it lands in ~/Downloads intact.
func TestFileRoundTrip(t *testing.T) {
	self.Name = "tester"
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() { c, _ := ln.Accept(); handle(c) }()
	p := &peer{Addr: "127.0.0.1", beacon: beacon{Port: ln.Addr().(*net.TCPAddr).Port, Name: "peer"}}
	data := bytes.Repeat([]byte("landrop"), 1<<18) // ~1.8 MB
	name := "landrop_test_" + time.Now().Format("150405.000") + ".bin"
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, "Downloads", name)
	defer os.Remove(path)
	// simulate an interrupted transfer: half the file already in the .part
	os.WriteFile(path+".part", data[:len(data)/2], 0o644)
	tmp := filepath.Join(t.TempDir(), "src")
	os.WriteFile(tmp, data, 0o644)
	f, _ := os.Open(tmp)
	defer f.Close()
	if err := send(p, header{Type: "file", From: "tester", Name: "../../" + name, Size: int64(len(data))}, f); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for i := 0; i < 50; i++ {
		got, _ = os.ReadFile(path)
		if len(got) == len(data) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("file mismatch: got %d bytes, want %d", len(got), len(data))
	}
}

// A beacon sent straight to a machine (not multicast) must register the sender
// as a peer at the address it came from.
func TestDirectBeacon(t *testing.T) {
	var ip net.IP // a LAN address: senders on none of our networks are ignored
	for _, l := range lanIfaces() {
		if !l.v6 {
			ip = net.ParseIP(l.ip)
			break
		}
	}
	if ip == nil {
		t.Skip("no IPv4 LAN interface")
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go readBeacons(c)
	out, _ := net.Dial("udp4", c.LocalAddr().String())
	defer out.Close()
	out.Write([]byte(`{"id":"direct-peer","name":"direct","port":4242}`))
	t.Cleanup(func() { mu.Lock(); delete(peers, "direct-peer"); mu.Unlock() })
	for i := 0; i < 100; i++ {
		if p, err := findPeer("direct-peer"); err == nil {
			if p.Addr != ip.String() || p.Port != 4242 {
				t.Fatalf("peer = %+v", p)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("direct beacon did not register the peer")
}

// Text that changes while the app runs must not change the size of its slot.
func TestFixedWidthKeepsItsSize(t *testing.T) {
	test.NewApp()
	l := widget.NewLabel("")
	l.Truncation = fyne.TextTruncateEllipsis
	slot := fixedWidth(l, sampleTransferName)
	empty := slot.MinSize()
	l.SetText(strings.Repeat("a much longer name than the slot was made for ", 3))
	if long := slot.MinSize(); empty != long {
		t.Fatalf("slot size follows its text: %v, %v", empty, long)
	}
}

func TestHumanBytes(t *testing.T) {
	for in, want := range map[float64]string{512: "512.0 B", 1500: "1.5 KB", 12.3e6: "12.3 MB", 2e9: "2.0 GB"} {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%v) = %q, want %q", in, got, want)
		}
	}
}

// The free space a peer reports over the wire is what the disk says.
func TestPeerFree(t *testing.T) {
	want, err := freeBytes(downloadsDir())
	if err != nil || want == 0 {
		t.Fatalf("freeBytes: %d, %v", want, err)
	}
	remotePw = "" // needs no passphrase
	got, err := peerFree(ctrlListener(t))
	if err != nil {
		t.Fatal(err)
	}
	if diff := int64(got) - int64(want); diff > 1<<30 || diff < -1<<30 { // other programs write meanwhile
		t.Errorf("peer reports %d bytes free, disk has %d", got, want)
	}
}

func TestAppIDMatchesFyneApp(t *testing.T) {
	b, err := os.ReadFile("FyneApp.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `ID = "`+appID+`"`) {
		t.Fatalf("FyneApp.toml ID differs from appID %q: preferences would split", appID)
	}
}

// A peer whose best path refuses connections is reached over its next path,
// which it keeps until the refused one has had refusedKeep to recover.
func TestDialFallsBackFromRefusedPath(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	b := beacon{ID: "fallback-peer", Name: "fallback", Port: ln.Addr().(*net.TCPAddr).Port}
	cable := peerAddr{b.ID, "::1"} // the listener is IPv4 only: ::1 refuses
	t.Cleanup(func() { mu.Lock(); delete(peers, b.ID); delete(refused, cable); mu.Unlock() })
	now := time.Now()
	heardAt(b, "::1", path{now, linkWired, false})
	heardAt(b, "127.0.0.1", path{now, linkWireless, true})
	want := func(addr string) {
		t.Helper()
		if p, _ := findPeer(b.ID); p.Addr != addr {
			t.Fatalf("path = %s, want %s", p.Addr, addr)
		}
	}
	want("::1")
	p, _ := findPeer(b.ID)
	c, err := dialPeer(p)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	want("127.0.0.1")
	heardAt(b, "::1", path{time.Now(), linkWired, false}) // the cable keeps beaconing
	want("127.0.0.1")
	mu.Lock()
	refused[cable] = time.Now() // refusedKeep is over
	mu.Unlock()
	heardAt(b, "::1", path{time.Now(), linkWired, false})
	want("::1")
}
