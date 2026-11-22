// Sync jobs: push and pull run detached. The MCP tools start a job and return
// at once (a large mirror can run far longer than any client's call timeout);
// status lists every job with its state and, once finished, its result.
package main

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

type syncJobState string

const (
	syncRunning syncJobState = "running"
	syncDone    syncJobState = "done"
	syncFailed  syncJobState = "failed"
)

type syncJob struct {
	ID      int          `json:"id"`
	Dir     direction    `json:"dir"` // send = push, receive = pull
	Peer    string       `json:"peer"`
	Local   string       `json:"local"`
	Remote  string       `json:"remote"`
	State   syncJobState `json:"state"`
	Started time.Time    `json:"started"`
	Ended   *time.Time   `json:"ended,omitempty"`
	Result  *syncResult  `json:"result,omitempty"` // when done
	Error   string       `json:"error,omitempty"`  // when failed
}

// syncResult is what a finished push/pull reports (a narrow copy of its
// ctrlResp, which would make status contain itself).
type syncResult struct {
	N       int64 `json:"n"`       // bytes of the source
	Sent    int64 `json:"sent"`    // bytes that crossed the network
	Files   int   `json:"files"`   // files compared or copied
	Skipped int   `json:"skipped"` // files unchanged by size and time
	Removed int   `json:"removed"` // entries deleted (mirror)
}

// ponytail: finished jobs are kept for the life of the process (a few hundred
// bytes each); add a cap if agents ever start thousands.
var (
	syncMu     sync.Mutex
	syncJobs   []*syncJob
	nextSyncID int
)

// startSync records a job and runs it in the background; it returns the job
// as it is at the start.
func startSync(p *peer, dir direction, local, remote string, run func() (ctrlResp, error)) syncJob {
	syncMu.Lock()
	nextSyncID++
	j := &syncJob{ID: nextSyncID, Dir: dir, Peer: p.Name, Local: local, Remote: remote, State: syncRunning, Started: time.Now()}
	syncJobs = append(syncJobs, j)
	start := *j
	syncMu.Unlock()
	go func() {
		r, err := run()
		if err == nil && !r.OK {
			err = errors.New(r.Err)
		}
		now := time.Now()
		syncMu.Lock()
		j.Ended = &now
		if err != nil {
			j.State, j.Error = syncFailed, err.Error()
		} else {
			j.State, j.Result = syncDone, &syncResult{N: r.N, Sent: r.Sent, Files: r.Files, Skipped: r.Skipped, Removed: r.Removed}
		}
		syncMu.Unlock()
		if err != nil {
			appendLog(fmt.Sprintf("sync job %d (%s %s, %s on %s) failed: %v", start.ID, dir, local, remote, p.Name, err))
		}
	}()
	return start
}

// syncJobList copies every job, oldest first.
func syncJobList() []syncJob {
	syncMu.Lock()
	defer syncMu.Unlock()
	out := make([]syncJob, 0, len(syncJobs))
	for _, j := range syncJobs {
		out = append(out, *j)
	}
	return out
}
