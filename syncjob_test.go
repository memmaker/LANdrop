package main

import (
	"errors"
	"testing"
	"time"
)

// TestSyncJob: a job starts running and ends done with its result, or failed
// with the error, including a refused reply (ok=false).
func TestSyncJob(t *testing.T) {
	p := &peer{beacon: beacon{Name: "peer"}}
	gate := make(chan struct{})
	ok := startSync(p, sending, "a", "b", func() (ctrlResp, error) { <-gate; return ctrlResp{OK: true, Sent: 7}, nil })
	bad := startSync(p, sending, "a", "b", func() (ctrlResp, error) { return ctrlResp{}, errors.New("boom") })
	refused := startSync(p, receiving, "a", "b", func() (ctrlResp, error) { return ctrlResp{Err: "no remote control"}, nil })
	if ok.State != syncRunning {
		t.Fatalf("start state %s", ok.State)
	}
	close(gate)
	find := func(id int) syncJob {
		for range 100 {
			for _, j := range syncJobList() {
				if j.ID == id && j.State != syncRunning {
					return j
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("job %d never finished", id)
		return syncJob{}
	}
	if j := find(ok.ID); j.State != syncDone || j.Result.Sent != 7 {
		t.Fatalf("ok job: %+v", j)
	}
	if j := find(bad.ID); j.State != syncFailed || j.Error != "boom" {
		t.Fatalf("bad job: %+v", j)
	}
	if j := find(refused.ID); j.State != syncFailed || j.Error != "no remote control" {
		t.Fatalf("refused job: %+v", j)
	}
}
