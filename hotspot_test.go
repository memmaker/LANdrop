package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A sender that lost its connection mid-file (a Wi-Fi mode switch) reconnects
// while the receiver still waits on the dead connection. The new connection
// must take over the .part and the file must arrive intact.
func TestResumeReplacesStalledReceiver(t *testing.T) {
	self.Name = "tester"
	p := ctrlListener(t)
	p.ID = "stalled-peer"
	mu.Lock()
	peers[p.ID] = p
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(peers, p.ID); mu.Unlock() })

	data := bytes.Repeat([]byte("hotspot"), 1<<18)
	name := "landrop_resume_" + time.Now().Format("150405.000") + ".bin"
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, "Downloads", name)
	t.Cleanup(func() { os.Remove(path); os.Remove(path + ".part") })
	h := header{Type: "file", From: "tester", Name: name, Size: int64(len(data))}

	// First connection: send half, then go silent without closing.
	stalled, err := net.Dial("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	json.NewEncoder(stalled).Encode(h)
	var off struct{ Offset int64 }
	json.NewDecoder(stalled).Decode(&off)
	half := len(data) / 2
	stalled.Write(data[:half])
	for i := 0; ; i++ { // wait until the receiver has written it
		if st, err := os.Stat(path + ".part"); err == nil && st.Size() == int64(half) {
			break
		}
		if i == 100 {
			t.Fatal("receiver never wrote the first half")
		}
		time.Sleep(20 * time.Millisecond)
	}

	src := filepath.Join(t.TempDir(), "src")
	os.WriteFile(src, data, 0o644)
	f, _ := os.Open(src)
	defer f.Close()
	if err := sendFileRetry(p, h, f); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for i := 0; i < 100; i++ {
		if got, _ = os.ReadFile(path); len(got) == len(data) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("file mismatch: got %d bytes, want %d", len(got), len(data))
	}
}

// A send whose peer stops taking bytes without closing (it changed network)
// must be dropped by the watchdog instead of hanging until TCP gives up.
func TestStalledSendIsDropped(t *testing.T) {
	self.Name = "tester"
	stallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { stallTimeout = 10 * time.Second })
	go watchStalls()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // a receiver that grants offset 0 and then never reads
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write([]byte("{\"offset\":0}\n"))
		time.Sleep(time.Minute)
	}()
	p := &peer{Addr: "127.0.0.1", beacon: beacon{Port: ln.Addr().(*net.TCPAddr).Port, Name: "frozen"}}

	src := filepath.Join(t.TempDir(), "src")
	f, _ := os.Create(src)
	defer f.Close()
	size := int64(256 << 20) // far more than the socket buffers hold
	f.Truncate(size)

	done := make(chan error, 1)
	go func() { done <- send(p, header{Type: "file", From: "tester", Name: "frozen.bin", Size: size}, f) }()
	select {
	case err := <-done:
		if err == nil || err == errCancelled {
			t.Fatalf("stalled send returned %v, want a connection error so it retries", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("stalled send was not dropped")
	}
}

// A hotspot invite makes a machine change its Wi-Fi network, so it must be
// refused without the shared passphrase and acted on with it.
func TestHotspotInviteNeedsPassphrase(t *testing.T) {
	self.Name = "tester"
	joined := make(chan hotspotCreds, 1)
	real := platform
	platform = hotspotOS{join: func(c hotspotCreds) error { joined <- c; return fmt.Errorf("fake: no Wi-Fi in tests") }}
	t.Cleanup(func() { platform = real })

	p := ctrlListener(t)
	p.ID = "host-peer"
	mu.Lock()
	peers[p.ID] = p
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(peers, p.ID); mu.Unlock() })
	inv := hotspotInvite{hotspotCreds: hotspotCreds{SSID: "zephyr-direct", Key: "k3y"}, Host: p.ID}

	remotePw = "secret"
	c, _ := net.Dial("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)))
	raw, _ := json.Marshal(inv)
	json.NewEncoder(c).Encode(header{Type: "hotspot", From: "stranger", Op: opHotspotJoin, Pass: "wrong", Data: raw})
	var resp ctrlResp
	json.NewDecoder(c).Decode(&resp)
	c.Close()
	if resp.OK || resp.Err == "" {
		t.Fatalf("invite with a bad passphrase was accepted: %+v", resp)
	}
	select {
	case <-joined:
		t.Fatal("Wi-Fi join ran without the passphrase")
	case <-time.After(100 * time.Millisecond):
	}

	if err := askHotspot(p, opHotspotJoin, inv); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-joined:
		if got != inv.hotspotCreds {
			t.Fatalf("joined %+v, want %+v", got, inv.hotspotCreds)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("accepted invite did not join the hotspot")
	}
	if m := currentMode(); m != wifiRouter {
		t.Fatalf("failed join left mode %s, want %s", m, wifiRouter)
	}
}
