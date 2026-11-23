package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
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

// A stall while the peer is still heard at the connection's address is a slow
// disk, not a dead connection: the watchdog waits, and drops only after
// hardStall, naming why.
func TestStallWithReachablePeerWaits(t *testing.T) {
	self.Name = "tester"
	stallTimeout, hardStall = 300*time.Millisecond, 2*time.Second
	t.Cleanup(func() { stallTimeout, hardStall = 10*time.Second, 2*time.Minute })
	go watchStalls()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // a receiver whose disk "hangs": grants offset 0, then never reads
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write([]byte("{\"offset\":0}\n"))
		time.Sleep(time.Minute)
	}()
	b := beacon{ID: "slow-disk", Port: ln.Addr().(*net.TCPAddr).Port, Name: "slowdisk"}
	stop := make(chan struct{})
	defer close(stop)
	go func() { // keep the peer heard at 127.0.0.1
		for {
			heardAt(b, "127.0.0.1", path{time.Now(), linkWired, true})
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() { mu.Lock(); delete(peers, b.ID); mu.Unlock() })
	p := &peer{Addr: "127.0.0.1", beacon: b}

	src := filepath.Join(t.TempDir(), "src")
	f, _ := os.Create(src)
	defer f.Close()
	size := int64(256 << 20)
	f.Truncate(size)

	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- send(p, header{Type: "file", From: "tester", Name: "slow.bin", Size: size}, f) }()
	select {
	case err := <-done:
		if time.Since(start) < hardStall {
			t.Fatalf("dropped after %s, before hardStall, while the peer was reachable: %v", time.Since(start), err)
		}
		if err == nil || !strings.Contains(err.Error(), "still reachable") {
			t.Fatalf("err = %v, want it to name why the connection was dropped", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("stall was never dropped")
	}
}

// A hotspot invite makes a machine change its Wi-Fi network, so it must be
// refused without the shared passphrase and acted on with it.
func TestHotspotInviteNeedsPassphrase(t *testing.T) {
	self.Name = "tester"
	joined := make(chan hotspotCreds, 1)
	real := platform
	platform = hotspotOS{join: func(c hotspotCreds) error {
		select {
		case joined <- c:
		default: // a retry
		}
		return fmt.Errorf("fake: no Wi-Fi in tests")
	}}
	hotspotJoinTimeout = 300 * time.Millisecond
	t.Cleanup(func() {
		wifiMu.Lock() // the join attempt has ended
		platform, hotspotJoinTimeout = real, 90*time.Second
		wifiMu.Unlock()
	})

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
		t.Fatalf("join in progress shows mode %s, want %s until the host is reached", m, wifiRouter)
	}
}

// A machine that is not hosting follows its peers' beacons: a hosting peer puts
// it in client mode (an app restarted during hotspot mode), and that host no
// longer hosting puts it back (a leave that never arrived).
func TestModeFollowsHostBeacon(t *testing.T) {
	host := beacon{ID: "host-1", Name: "host", Port: 1, Hosting: true}
	from := &net.UDPAddr{IP: net.IPv4(192, 168, 137, 1)}
	t.Cleanup(func() { mu.Lock(); delete(peers, host.ID); mu.Unlock(); setMode(wifiRouter, "") })

	heard(host, from)
	followHost(host)
	if m := currentMode(); m != wifiClient {
		t.Fatalf("mode = %s with a hosting peer, want %s", m, wifiClient)
	}
	other := beacon{ID: "bystander", Name: "other", Port: 2}
	followHost(other)
	if m := currentMode(); m != wifiClient {
		t.Fatalf("a peer that is not the host ended client mode")
	}
	host.Hosting = false
	followHost(host)
	if m := currentMode(); m != wifiRouter {
		t.Fatalf("mode = %s after the host stopped hosting, want %s", m, wifiRouter)
	}
}

// A peer keeps its best fresh path: IPv4 over IPv6 link-local on the same
// medium, a cable over Wi-Fi, and falls back once the better path goes quiet.
func TestPeerPathRanking(t *testing.T) {
	b := beacon{ID: "dual-peer", Name: "dual", Port: 1}
	t.Cleanup(func() { mu.Lock(); delete(peers, b.ID); mu.Unlock() })
	now := time.Now()
	wifi4 := path{now, linkWireless, true}
	wifi6 := path{now, linkWireless, false}
	cable6 := path{now, linkWired, false}
	want := func(addr string, l link) {
		t.Helper()
		if p, _ := findPeer(b.ID); p.Addr != addr || p.Link != l {
			t.Fatalf("path = %s %s, want %s %s", p.Addr, p.Link, addr, l)
		}
	}
	heardAt(b, "10.0.0.7", wifi4)
	heardAt(b, "fe80::1%wlan", wifi6)
	want("10.0.0.7", linkWireless)
	heardAt(b, "fe80::2%eth", cable6)
	want("fe80::2%eth", linkWired)
	heardAt(b, "10.0.0.7", wifi4)
	want("fe80::2%eth", linkWired)
	later := path{now.Add(2 * pathFresh), linkWireless, true} // cable unplugged
	heardAt(b, "10.0.0.7", later)
	want("10.0.0.7", linkWireless)
}

// A beacon from an address on none of our networks is no path: replies would
// leave by the default route.
func TestOffNetSenderIgnored(t *testing.T) {
	b := beacon{ID: "offnet-peer", Name: "offnet", Port: 1}
	t.Cleanup(func() { mu.Lock(); delete(peers, b.ID); mu.Unlock() })
	heard(b, &net.UDPAddr{IP: net.IPv4(203, 0, 113, 5)}) // TEST-NET-3
	if _, err := findPeer(b.ID); err == nil {
		t.Fatal("off-net sender registered as a peer")
	}
}
