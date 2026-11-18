// Status: a snapshot of what this machine is doing right now. Served by the MCP
// "status" tool for the gateway machine itself or, as control op "status", for
// a peer.
package main

import (
	"os"
	"sort"
	"sync"
	"time"
)

type direction string

const (
	sending   direction = "send"
	receiving direction = "receive"
)

var arrows = map[direction]string{sending: "→ ", receiving: "← "}

// transferState tells a transfer that is moving bytes from a send that lost
// its connection and is waiting to resume.
type transferState string

const (
	xferRunning transferState = "running"
	xferWaiting transferState = "waiting"
)

type transferInfo struct {
	Name    string        `json:"name"`
	Dir     direction     `json:"dir"`
	State   transferState `json:"state"`
	Peer    string        `json:"peer"` // display name of the other side
	Done    int64         `json:"done"` // bytes
	Size    int64         `json:"size"` // bytes
	Started time.Time     `json:"started"`
}

type jobInfo struct {
	From    string    `json:"from"` // who requested it
	Line    string    `json:"line"`
	Started time.Time `json:"started"`
}

type status struct {
	Name          string         `json:"name"`
	RemoteControl bool           `json:"remote_control"`
	WifiMode      wifiMode       `json:"wifi_mode"`
	Transfers     []transferInfo `json:"transfers"`
	ExecJobs      []jobInfo      `json:"exec_jobs"`
}

// Chat-style file transfers: the running ones in either direction, and sends
// waiting to resume, keyed by their source file.
var (
	xferMu  sync.Mutex
	xfers   = map[*progress]struct{}{}
	waiting = map[*os.File]transferInfo{}
)

// setWaiting marks the send of f as waiting to resume; nil clears it.
func setWaiting(f *os.File, info *transferInfo) {
	xferMu.Lock()
	defer xferMu.Unlock()
	if info == nil {
		delete(waiting, f)
		return
	}
	if old, ok := waiting[f]; ok {
		info.Started = old.Started // waiting since the first failure
	}
	waiting[f] = *info
}

func snapshot() status {
	s := status{Name: myName(), RemoteControl: remoteAllowed(), WifiMode: currentMode(), Transfers: []transferInfo{}, ExecJobs: []jobInfo{}}
	xferMu.Lock()
	for p := range xfers {
		s.Transfers = append(s.Transfers, transferInfo{Name: p.name, Dir: p.dir, State: xferRunning, Peer: p.peer, Done: p.n.Load(), Size: p.of, Started: p.start})
	}
	for _, w := range waiting {
		s.Transfers = append(s.Transfers, w)
	}
	xferMu.Unlock()
	runMu.Lock()
	for _, j := range running {
		s.ExecJobs = append(s.ExecJobs, j.info)
	}
	runMu.Unlock()
	sort.Slice(s.Transfers, func(i, j int) bool { return s.Transfers[i].Started.Before(s.Transfers[j].Started) })
	sort.Slice(s.ExecJobs, func(i, j int) bool { return s.ExecJobs[i].Started.Before(s.ExecJobs[j].Started) })
	return s
}
