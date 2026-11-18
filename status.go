// Status: a snapshot of what this machine is doing right now. Served by the MCP
// "status" tool for the gateway machine itself or, as control op "status", for
// a peer.
package main

import (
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

type transferInfo struct {
	Name    string    `json:"name"`
	Dir     direction `json:"dir"`
	Peer    string    `json:"peer"` // display name of the other side
	Done    int64     `json:"done"` // bytes
	Size    int64     `json:"size"` // bytes
	Started time.Time `json:"started"`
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

// Running chat-style file transfers, in either direction.
var (
	xferMu sync.Mutex
	xfers  = map[*progress]struct{}{}
)

func snapshot() status {
	s := status{Name: myName(), RemoteControl: remoteAllowed(), WifiMode: currentMode(), Transfers: []transferInfo{}, ExecJobs: []jobInfo{}}
	xferMu.Lock()
	for p := range xfers {
		s.Transfers = append(s.Transfers, transferInfo{Name: p.name, Dir: p.dir, Peer: p.peer, Done: p.n.Load(), Size: p.of, Started: p.start})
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
