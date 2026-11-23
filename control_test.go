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

// ctrlListener starts a handle() loop on loopback and returns a peer pointing at it.
func ctrlListener(t *testing.T) *peer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	return &peer{Addr: "127.0.0.1", beacon: beacon{Port: ln.Addr().(*net.TCPAddr).Port, Name: "peer"}}
}

// Pushes a folder to a peer and pulls it back over parallel sessions; a
// re-run skips every file by size and mtime, checksum compares them all.
func TestControlFiles(t *testing.T) {
	self.Name = "tester"
	remoteOn, remotePw = true, "secret"
	p := ctrlListener(t)

	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	files := map[string][]byte{
		"a.bin":     bytes.Repeat([]byte("landrop-files-0123456789"), 100000), // ~2.4 MB, 3 blocks
		"sub/b.txt": []byte("small"),
		"sub/empty": nil,
	}
	for rel, data := range files {
		path := filepath.Join(src, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(root string) {
		t.Helper()
		for rel, data := range files {
			if got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("%s in %s: %d bytes, want %d (%v)", rel, root, len(got), len(data), err)
			}
		}
	}
	o := syncOpts{Mode: syncMirror, Conns: 2}
	pushed := filepath.Join(dir, "pushed")
	if r, err := push(p, src, pushed, o); err != nil || r.Files != 3 {
		t.Fatalf("push: %+v err=%v", r, err)
	}
	check(pushed)
	if r, err := push(p, src, pushed, o); err != nil || r.Files != 0 || r.Skipped != 3 || r.Sent != 0 {
		t.Fatalf("re-push not skipped: %+v err=%v", r, err)
	}
	o.Checksum = true
	if r, err := push(p, src, pushed, o); err != nil || r.Files != 3 || r.Sent != 0 {
		t.Fatalf("checksum push: %+v err=%v", r, err)
	}

	pulled := filepath.Join(dir, "pulled")
	if r, err := pull(p, pushed, pulled, syncOpts{Mode: syncAdditive, Conns: 1}); err != nil || r.Files != 3 {
		t.Fatalf("pull: %+v err=%v", r, err)
	}
	check(pulled)
	one := filepath.Join(dir, "one.bin")
	if r, err := pull(p, filepath.Join(pushed, "a.bin"), one, syncOpts{Mode: syncAdditive, Conns: 1}); err != nil || r.Files != 1 {
		t.Fatalf("pull file: %+v err=%v", r, err)
	}
	if got, _ := os.ReadFile(one); !bytes.Equal(got, files["a.bin"]) {
		t.Fatal("single-file pull mismatch")
	}
}

// Status of a peer must list its running transfers and exec jobs, and drop
// them once they finish.
func TestControlStatus(t *testing.T) {
	self.Name = "tester"
	remoteOn, remotePw = true, "secret"
	p := ctrlListener(t)

	pr := newProgress(nil, nil, receiving, "big.iso", "big.iso", "sender", 10, 100)
	id := registerJob(func() {}, jobInfo{From: "agent", Line: "build.cmd"})
	r, err := callControl(p, "status", struct{}{})
	if err != nil || !r.OK {
		t.Fatalf("status failed: %+v %v", r, err)
	}
	want := transferInfo{Name: "big.iso", Dir: receiving, Peer: "sender", Done: 10, Size: 100}
	if got := r.Stat.Transfers; len(got) != 1 || got[0].Name != want.Name || got[0].Dir != want.Dir || got[0].Peer != want.Peer || got[0].Done != want.Done || got[0].Size != want.Size {
		t.Fatalf("transfers = %+v, want %+v", got, want)
	}
	if got := r.Stat.ExecJobs; len(got) != 1 || got[0].Line != "build.cmd" || got[0].From != "agent" {
		t.Fatalf("exec jobs = %+v", got)
	}
	if !r.Stat.RemoteControl {
		t.Fatal("remote control reported off")
	}

	pr.done()
	unregisterJob(id)
	if r, _ = callControl(p, "status", struct{}{}); len(r.Stat.Transfers) != 0 || len(r.Stat.ExecJobs) != 0 {
		t.Fatalf("finished work still listed: %+v", r.Stat)
	}
}

// Round-trips an exec request through the real handle() -> handleControl() path
// and checks the passphrase gate and the output.
func TestControlExec(t *testing.T) {
	self.Name = "tester"
	remoteOn, remotePw = true, "secret"

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	p := &peer{Addr: "127.0.0.1", beacon: beacon{Port: ln.Addr().(*net.TCPAddr).Port, Name: "peer"}}

	r, err := callControl(p, "exec", execArgs{Line: "echo hello-landrop"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK || !strings.Contains(r.Out, "hello-landrop") {
		t.Fatalf("exec failed: %+v", r)
	}

	// Quotes must reach the shell as typed, not backslash-escaped (cmd on Windows).
	r, err = callControl(p, "exec", execArgs{Line: `echo "a|b"`})
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK || !strings.Contains(r.Out, "a|b") || strings.Contains(r.Out, `\`) {
		t.Fatalf("quoted exec mangled: %+v", r)
	}

	// Wrong passphrase must be rejected (receiver keeps "secret").
	c, _ := net.Dial("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)))
	json.NewEncoder(c).Encode(header{Type: "control", From: "tester", Op: "exec", Pass: "wrong"})
	var resp ctrlResp
	json.NewDecoder(c).Decode(&resp)
	c.Close()
	if resp.OK || resp.Err == "" {
		t.Fatalf("bad passphrase was not rejected: %+v", resp)
	}

	// Disabled toggle must be rejected.
	remoteOn = false
	r, _ = callControl(p, "exec", execArgs{Line: "echo nope"})
	if r.OK {
		t.Fatalf("disabled remote control still ran: %+v", r)
	}
}

func TestMouseInputRejects(t *testing.T) {
	for _, a := range []inputArgs{
		{Mouse: "wiggle"},
		{Mouse: "click", Button: "fourth"},
		{Mouse: "click", X: 1.5},
	} {
		if err := mouseInput(a); err == nil {
			t.Errorf("%+v accepted", a)
		}
	}
}

func TestExecArgvVerbatim(t *testing.T) {
	const arg = `imagename eq "GRW.exe" | findstr x`
	r := runExec(execArgs{Argv: []string{"printf", "%s", arg}}, "tester")
	if !r.OK || r.Out != arg {
		t.Fatalf("got %+v", r)
	}
	if r := runExec(execArgs{Line: "true", Argv: []string{"true"}}, "tester"); r.OK {
		t.Fatal("line and argv together accepted")
	}
}

func TestExecShells(t *testing.T) {
	for _, sh := range []execShell{shellDefault, shellSh, shellZsh, shellBash} {
		if r := runExec(execArgs{Shell: sh, Line: `printf '%s' "a | b"`}, "tester"); !r.OK || r.Out != "a | b" {
			t.Errorf("%q: %+v", sh, r)
		}
	}
	if r := runExec(execArgs{Shell: shellCmd, Line: "echo"}, "tester"); r.OK || r.Err == "" {
		t.Errorf("cmd on macOS accepted: %+v", r)
	}
}

// A push whose connections are dropped mid-file reconnects and finishes: the
// interrupted file resumes, the result is an exact copy.
func TestPushReconnects(t *testing.T) {
	self.Name = "tester"
	remoteOn, remotePw = true, "secret"
	p := ctrlListener(t)
	p.ID = "reconnect-peer"
	mu.Lock()
	peers[p.ID] = p
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(peers, p.ID); mu.Unlock() })

	dir := t.TempDir()
	src, dst := filepath.Join(dir, "big.bin"), filepath.Join(dir, "copy.bin")
	data := make([]byte, 512<<20)
	for i := range data {
		data[i] = byte(i * 7)
	}
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	go func() { // drop every connection once bytes move
		for range 200 {
			time.Sleep(10 * time.Millisecond)
			xferMu.Lock()
			moving := false
			for pr := range xfers {
				moving = moving || pr.n.Load() > 0
			}
			xferMu.Unlock()
			if moving {
				interruptTransfers()
				return
			}
		}
	}()
	if _, err := push(p, src, dst, syncOpts{Mode: syncAdditive, Conns: 1}); err != nil {
		t.Fatalf("push after a dropped connection: %v", err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, data) {
		t.Fatalf("copy differs: %d bytes, want %d", len(got), len(data))
	}
}
