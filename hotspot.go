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
	start   func() (hotspotCreds, error) // turn the hotspot on
	stop    func() error                 // turn it off
	join    func(hotspotCreds) error     // connect this machine's Wi-Fi to a hotspot
}

// How long a client waits to see the host on the hotspot network after joining.
const hotspotJoinTimeout = 45 * time.Second

var (
	wifiMu      sync.Mutex // held for a whole mode change; they take seconds
	mode        = wifiRouter
	hotspotHost string // peer ID of the host, while wifiClient

	onWifiMode = func(wifiMode) {} // GUI hook
)

func currentMode() wifiMode { mu.Lock(); defer mu.Unlock(); return mode }

func setMode(m wifiMode, host string) {
	mu.Lock()
	mode, hotspotHost = m, host
	mu.Unlock()
	appendLog("Wi-Fi mode: " + string(m))
	onWifiMode(m)
}

// toggleHotspot is the Hotspot button: it turns hotspot mode on or off for the
// whole LAN, from any machine. preferred is the peer selected in the list, if any.
func toggleHotspot(preferred *peer) error {
	mu.Lock()
	m, host := mode, hotspotHost
	mu.Unlock()
	switch m {
	case wifiHost:
		return unhostHotspot()
	case wifiClient:
		p, err := findPeer(host)
		if err != nil { // host is gone; so is its hotspot
			setMode(wifiRouter, "")
			return nil
		}
		return askHotspot(p, opHotspotStop, nil)
	}
	if platform.canHost {
		return hostHotspot()
	}
	if preferred != nil && preferred.Host {
		return askHotspot(preferred, opHotspotHost, nil)
	}
	for _, p := range sortedPeers() {
		if p.Host {
			return askHotspot(p, opHotspotHost, nil)
		}
	}
	return fmt.Errorf("no machine on the LAN can host a hotspot (it needs a Windows peer)")
}

// hostHotspot turns the hotspot on and invites every known peer.
func hostHotspot() error {
	wifiMu.Lock()
	defer wifiMu.Unlock()
	if currentMode() != wifiRouter {
		return fmt.Errorf("already in %s mode", currentMode())
	}
	creds, err := platform.start()
	if err != nil {
		return fmt.Errorf("start hotspot: %w", err)
	}
	setMode(wifiHost, "")
	mu.Lock()
	id := self.ID
	mu.Unlock()
	// ponytail: only peers known right now are invited; re-invite on a timer if latecomers matter
	for _, p := range sortedPeers() {
		if err := askHotspot(p, opHotspotJoin, hotspotInvite{hotspotCreds: creds, Host: id}); err != nil {
			appendLog(fmt.Sprintf("%s did not join the hotspot: %v", p.Name, err))
		}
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
	reply := func(resp ctrlResp) { b, _ := json.Marshal(resp); c.Write(b) }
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
	if err := platform.join(inv.hotspotCreds); err != nil {
		return fmt.Errorf("join hotspot %q: %w", inv.SSID, err)
	}
	for deadline := time.Now().Add(hotspotJoinTimeout); ; time.Sleep(500 * time.Millisecond) {
		if p, err := findPeer(inv.Host); err == nil && p.Addr != routerAddr {
			setMode(wifiClient, inv.Host)
			interruptTransfers() // any that reconnected over the router while Wi-Fi was switching
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("joined hotspot %q but %s is not visible on it", inv.SSID, host.Name)
		}
	}
}
