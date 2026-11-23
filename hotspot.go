// Hotspot mode: all LANdrop machines leave the router and talk over a direct
// Wi-Fi link hosted by one of them, then return. See HOTSPOT.md.
//
// A request is honoured only when the shared passphrase matches: it makes a
// machine change its Wi-Fi network, so it is not open to anyone on the LAN.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"
)

type wifiMode string

const (
	wifiRouter wifiMode = "router"         // normal: on the Wi-Fi router's network
	wifiHost   wifiMode = "hotspot-host"   // this machine runs the hotspot
	wifiClient wifiMode = "hotspot-client" // this machine joined a peer's hotspot
)

// Ops of a header{Type:"hotspot"} request.
const (
	opHotspotHost  = "host"  // to a machine that can host: start a hotspot and invite everyone
	opHotspotJoin  = "join"  // from the host: join my hotspot (Data: hotspotInvite)
	opHotspotLeave = "leave" // from the host: the hotspot is going away
	opHotspotStop  = "stop"  // to the host: stop the hotspot
)

type hotspotCreds struct {
	SSID string `json:"ssid"`
	Key  string `json:"key"`
}

type hotspotInvite struct {
	hotspotCreds
	Host string `json:"host"` // peer ID of the host
}

// hotspotOS is the platform's Wi-Fi control; tests swap it for a fake.
type hotspotOS struct {
	canHost bool
	// leavesRouter: hosting takes this machine off the router's network (macOS).
	leavesRouter bool
	creds        func() (hotspotCreds, error) // the SSID and key the hotspot will use
	start        func(hotspotCreds) error     // turn the hotspot on
	stop         func() error                 // turn it off
	join         func(hotspotCreds) error     // ask this machine's Wi-Fi to connect to a hotspot
	forget       func(hotspotCreds) error     // optional: remove what join left in the system's Wi-Fi settings
	// hosting, optional: is the system's hotspot on right now? It outlives the
	// app on Windows, so the app asks at startup instead of assuming.
	hosting func() (bool, error)
	// linkLocal: discover peers over IPv6 link-local on this interface. Needed
	// where a hotspot hands out no IPv4 addresses (a Mac's).
	linkLocal func(ifname string) bool
	// wired, optional: names of the interfaces that run over a cable. Peers
	// are discovered on them over IPv6 link-local too (a direct cable has no
	// DHCP), and a path over them beats Wi-Fi.
	wired func() map[string]bool
}

// How long a client keeps trying to reach the host on the hotspot, and how
// often it asks its Wi-Fi to join again: the invite arrives before the hotspot
// is on the air.
var ( // vars: tests shorten them
	hotspotJoinTimeout = 90 * time.Second
	hotspotJoinRetry   = 15 * time.Second
)

var (
	wifiMu      sync.Mutex // held for a whole mode change; they take seconds
	mode        = wifiRouter
	hotspotHost string       // peer ID of the host, while wifiClient
	joined      hotspotCreds // the hotspot this machine joined, while wifiClient; guarded by wifiMu

	onWifiMode = func(wifiMode) {} // GUI hook
)

func currentMode() wifiMode { mu.Lock(); defer mu.Unlock(); return mode }

func setMode(m wifiMode, host string) {
	mu.Lock()
	mode, hotspotHost = m, host
	self.Hosting = m == wifiHost // told to peers in our beacon
	mu.Unlock()
	appendLog("Wi-Fi mode: " + string(m))
	onWifiMode(m)
}

// restoreMode sets the mode from what the system is actually doing, at startup.
func restoreMode() {
	if platform.hosting == nil {
		return
	}
	on, err := platform.hosting()
	if err != nil {
		appendLog("hotspot state: " + err.Error())
		return
	}
	if on {
		setMode(wifiHost, "")
	}
}

// followHost keeps a machine that is not hosting in step with what peers'
// beacons say: a peer hosting a hotspot puts it in client mode, and its host
// no longer hosting puts it back in router mode. This covers what the
// join/leave requests cannot: an app restarted during hotspot mode, and a
// leave that never arrived. Client mode therefore means "a peer's hotspot is
// active", also on a machine that could not join it.
func followHost(b beacon) {
	mu.Lock()
	m, current := mode, hotspotHost
	_, currentOnline := peers[current]
	mu.Unlock()
	switch {
	case b.Hosting && (m == wifiRouter || (m == wifiClient && !currentOnline)):
		setMode(wifiClient, b.ID)
	case !b.Hosting && m == wifiClient && b.ID == current:
		interruptTransfers() // they resume over the router
		setMode(wifiRouter, "")
	}
}

// toggleHotspot is the Hotspot button: it turns hotspot mode on or off for the
// whole LAN, from any machine. Turning it on, the machine named by host hosts;
// nil means this machine if it can, else the first peer that can.
func toggleHotspot(host *peer) error {
	mu.Lock()
	m, current := mode, hotspotHost
	mu.Unlock()
	switch m {
	case wifiHost:
		return unhostHotspot()
	case wifiClient:
		p, err := findPeer(current)
		if err != nil { // host is gone; so is its hotspot
			setMode(wifiRouter, "")
			return nil
		}
		return askHotspot(p, opHotspotStop, nil)
	}
	if host != nil {
		return askHotspot(host, opHotspotHost, nil)
	}
	if platform.canHost {
		return hostHotspot()
	}
	for _, p := range sortedPeers() {
		if p.Host {
			return askHotspot(p, opHotspotHost, nil)
		}
	}
	return fmt.Errorf("no machine on the LAN can host a hotspot")
}

// hostHotspot invites every known peer, then turns the hotspot on. The invites
// go first because a host that leaves the router cannot reach anyone afterwards;
// clients keep trying to join until the hotspot is on the air.
func hostHotspot() error {
	wifiMu.Lock()
	defer wifiMu.Unlock()
	if currentMode() != wifiRouter {
		return fmt.Errorf("already in %s mode", currentMode())
	}
	creds, err := platform.creds()
	if err != nil {
		return fmt.Errorf("hotspot settings: %w", err)
	}
	mu.Lock()
	id := self.ID
	mu.Unlock()
	// ponytail: only peers known right now are invited; re-invite on a timer if latecomers matter
	for _, p := range sortedPeers() {
		if err := askHotspot(p, opHotspotJoin, hotspotInvite{hotspotCreds: creds, Host: id}); err != nil {
			appendLog(fmt.Sprintf("%s will not join the hotspot: %v", p.Name, err))
		}
	}
	if err := platform.start(creds); err != nil {
		return fmt.Errorf("start hotspot: %w", err) // invited clients give up after hotspotJoinTimeout
	}
	setMode(wifiHost, "")
	if platform.leavesRouter {
		interruptTransfers() // they resume over the hotspot
	}
	return nil
}

// unhostHotspot tells the clients, then turns the hotspot off. Clients return
// to their own Wi-Fi network once the hotspot is gone.
func unhostHotspot() error {
	wifiMu.Lock()
	defer wifiMu.Unlock()
	if currentMode() != wifiHost {
		return fmt.Errorf("not hosting a hotspot")
	}
	for _, p := range sortedPeers() {
		if err := askHotspot(p, opHotspotLeave, nil); err != nil {
			appendLog(fmt.Sprintf("could not tell %s the hotspot is stopping: %v", p.Name, err))
		}
	}
	interruptTransfers() // they resume over the router
	if err := platform.stop(); err != nil {
		return fmt.Errorf("stop hotspot: %w", err)
	}
	setMode(wifiRouter, "")
	return nil
}

// askHotspot sends one hotspot request to p and returns the peer's verdict.
func askHotspot(p *peer, op string, data any) error {
	r, err := request(p, "hotspot", op, data)
	if err != nil {
		return err
	}
	if !r.OK {
		return fmt.Errorf("%s: %s", p.Name, r.Err)
	}
	return nil
}

// handleHotspot serves one hotspot request. It replies before acting on
// anything that changes this machine's network, since that kills the connection.
func handleHotspot(c net.Conn, h header) {
	reply := func(resp ctrlResp) {
		if err := writeReply(c, resp); err != nil {
			appendLog("reply to " + h.From + ": " + err.Error())
		}
	}
	if remotePass() == "" || h.Pass != remotePass() {
		appendLog("rejected hotspot " + h.Op + " from " + h.From + " (bad passphrase)")
		reply(ctrlResp{Err: "bad passphrase"})
		return
	}
	appendLog(fmt.Sprintf("hotspot %s from %s", h.Op, h.From))
	switch h.Op {
	case opHotspotHost:
		if !platform.canHost {
			reply(ctrlResp{Err: "this machine cannot host a hotspot"})
			return
		}
		reply(ctrlResp{OK: true})
		c.Close() // the requester is about to be invited over a new connection
		if err := hostHotspot(); err != nil {
			appendLog("error: " + err.Error())
		}
	case opHotspotStop:
		reply(ctrlResp{OK: true})
		c.Close()
		if err := unhostHotspot(); err != nil {
			appendLog("error: " + err.Error())
		}
	case opHotspotJoin:
		var inv hotspotInvite
		if err := json.Unmarshal(h.Data, &inv); err != nil || inv.SSID == "" || inv.Host == "" {
			reply(ctrlResp{Err: "bad invite"})
			return
		}
		if m := currentMode(); m != wifiRouter {
			reply(ctrlResp{Err: "already in " + string(m) + " mode"})
			return
		}
		reply(ctrlResp{OK: true})
		c.Close()
		if err := joinHotspot(inv); err != nil {
			appendLog("error: " + err.Error())
		}
	case opHotspotLeave:
		reply(ctrlResp{OK: true})
		c.Close()
		wifiMu.Lock()
		defer wifiMu.Unlock()
		if currentMode() == wifiClient {
			interruptTransfers() // they resume over the router
			setMode(wifiRouter, "")
			if platform.forget != nil {
				if err := platform.forget(joined); err != nil {
					appendLog("error: " + err.Error())
				}
			}
		}
	default:
		reply(ctrlResp{Err: "unknown op: " + h.Op})
	}
}

// joinHotspot moves this machine onto the host's hotspot and confirms the host
// is reachable there.
func joinHotspot(inv hotspotInvite) error {
	wifiMu.Lock()
	defer wifiMu.Unlock()
	host, err := findPeer(inv.Host)
	if err != nil {
		return err
	}
	routerAddr := host.Addr
	interruptTransfers() // they resume over the hotspot
	var asked time.Time
	var joinErr error
	for deadline := time.Now().Add(hotspotJoinTimeout); ; time.Sleep(500 * time.Millisecond) {
		if p, err := findPeer(inv.Host); err == nil && p.Addr != routerAddr {
			joined = inv.hotspotCreds
			setMode(wifiClient, inv.Host)
			interruptTransfers() // any that reconnected over the router while Wi-Fi was switching
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is not visible on hotspot %q (last join attempt: %v)", host.Name, inv.SSID, joinErr)
		}
		if time.Since(asked) > hotspotJoinRetry {
			asked = time.Now()
			if joinErr = platform.join(inv.hotspotCreds); joinErr != nil {
				appendLog(fmt.Sprintf("joining hotspot %q: %v", inv.SSID, joinErr))
			}
		}
	}
}
