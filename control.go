// Remote control: a peer executes a request only when its "Allow Remote Control"
// toggle is on and the shared passphrase matches. Requests arrive over the same
// TCP transport as chat and file transfer, as header{Type:"control"}.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type execArgs struct {
	Line    string `json:"line"`              // run through the platform shell
	Dir     string `json:"dir,omitempty"`     // working directory
	Timeout int    `json:"timeout,omitempty"` // seconds; 0 => 60
}

type launchArgs struct {
	App  string   `json:"app"`
	Args []string `json:"args,omitempty"`
}

type inputArgs struct {
	Text string `json:"text,omitempty"` // literal text to type
	Key  string `json:"key,omitempty"`  // one key or chord, e.g. "enter", "cmd+c"
}

type screenshotArgs struct {
	Display int `json:"display,omitempty"` // 0 = primary
}

type logArgs struct {
	Lines int `json:"lines,omitempty"` // newest n lines; 0 => all kept
}

type putArgs struct {
	Path string `json:"path"` // destination path on the peer
	Size int64  `json:"size"`
	// Delta: the sender speaks delta copy; the peer answers with block sums
	// of the existing file and patches it in place.
	Delta bool `json:"delta,omitempty"`
}

type getArgs struct {
	Path  string `json:"path"` // source path on the peer
	Delta bool   `json:"delta,omitempty"`
	Sums  []byte `json:"sums,omitempty"` // block sums of the requester's copy
}

// ctrlResp is the reply to any control request.
type ctrlResp struct {
	OK   bool   `json:"ok"`
	Err  string `json:"err,omitempty"`
	Out  string `json:"out,omitempty"`
	Code int    `json:"code"`
	N    int64  `json:"n,omitempty"`    // byte count, for put/get
	Sent int64  `json:"sent,omitempty"` // file bytes that crossed the network (delta copy)
	// Delta: this side speaks delta copy for the put/get in progress; Sums are
	// its block sums for a put.
	Delta bool     `json:"delta,omitempty"`
	Sums  []byte   `json:"sums,omitempty"`
	Img   []byte   `json:"img,omitempty"`  // PNG, for screenshot (JSON-encoded as base64)
	Stat  *status  `json:"stat,omitempty"` // for status
	Log   []string `json:"log,omitempty"`  // for log
	Free  uint64   `json:"free,omitempty"` // for a disk request
}

// handleDisk answers a "disk" request: the bytes left where received files
// land. It needs no passphrase; it only tells whether a transfer would fit.
func handleDisk(c net.Conn) {
	free, err := freeBytes(downloadsDir())
	resp := ctrlResp{OK: err == nil, Free: free}
	if err != nil {
		resp.Err = err.Error()
	}
	b, _ := json.Marshal(resp)
	c.Write(b)
}

// peerFree asks p how many bytes are left where its received files land.
func peerFree(p *peer) (uint64, error) {
	r, err := request(p, "disk", "", struct{}{})
	if err != nil {
		return 0, err
	}
	if !r.OK {
		return 0, fmt.Errorf("%s", r.Err)
	}
	return r.Free, nil
}

// job is one in-flight exec. Every exec registers here so the kill switch can
// stop all running remote commands at once and status can report them.
type job struct {
	cancel context.CancelFunc
	info   jobInfo
}

var (
	runMu   sync.Mutex
	running = map[int]job{}
	runSeq  int
)

func registerJob(c context.CancelFunc, info jobInfo) int {
	runMu.Lock()
	defer runMu.Unlock()
	runSeq++
	running[runSeq] = job{cancel: c, info: info}
	return runSeq
}

func unregisterJob(id int) {
	runMu.Lock()
	defer runMu.Unlock()
	delete(running, id)
}

// killAll cancels every in-flight remote command. Returns how many were running.
func killAll() int {
	runMu.Lock()
	defer runMu.Unlock()
	n := len(running)
	for id, j := range running {
		j.cancel()
		delete(running, id)
	}
	return n
}

// handleControl verifies the toggle and passphrase, then dispatches. It writes
// one ctrlResp back on c (newline-free, so a following byte stream is clean).
// r is the buffered reader over c, already positioned past the header line.
func handleControl(c net.Conn, r *bufio.Reader, h header) {
	reply := func(resp ctrlResp) { b, _ := json.Marshal(resp); c.Write(b) }
	if !remoteAllowed() {
		reply(ctrlResp{Err: "remote control is disabled on this machine"})
		return
	}
	if remotePass() == "" || h.Pass != remotePass() {
		appendLog("rejected remote " + h.Op + " from " + h.From + " (bad passphrase)")
		reply(ctrlResp{Err: "bad passphrase"})
		return
	}
	appendLog(fmt.Sprintf("remote %s from %s", h.Op, h.From))
	setControlled(h.From + ": " + h.Op)
	defer setControlled("")
	switch h.Op {
	case "exec":
		var a execArgs
		json.Unmarshal(h.Data, &a)
		reply(runExec(a, h.From))
	case "launch":
		var a launchArgs
		json.Unmarshal(h.Data, &a)
		reply(runLaunch(a))
	case "screenshot":
		var a screenshotArgs
		json.Unmarshal(h.Data, &a)
		png, err := captureScreen(a.Display)
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true, Img: png})
	case "input":
		var a inputArgs
		json.Unmarshal(h.Data, &a)
		if err := sendInput(a); err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true})
	case "screen":
		reply(ctrlResp{OK: true})
		serveScreen(c, r, h.From)
	case "status":
		s := snapshot()
		reply(ctrlResp{OK: true, Stat: &s})
	case "log":
		var a logArgs
		json.Unmarshal(h.Data, &a)
		reply(ctrlResp{OK: true, Log: lastLog(a.Lines)})
	case "put":
		var a putArgs
		json.Unmarshal(h.Data, &a)
		recvFile(r, reply, a)
	case "update":
		var a putArgs
		json.Unmarshal(h.Data, &a)
		reply(ctrlResp{OK: true}) // ready; sender starts streaming
		if err := installUpdate(r, a.Size); err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true, N: a.Size})
		restartSoon()
	case "get":
		var a getArgs
		json.Unmarshal(h.Data, &a)
		sendFile(c, reply, a)
	default:
		reply(ctrlResp{Err: "unknown op: " + h.Op})
	}
}

// expandHome turns a leading ~/ into the peer's home directory.
func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// recvFile (op "put") writes an incoming byte stream to an explicit path. It
// acks readiness, reads exactly a.Size bytes, then reports the final status.
func recvFile(r *bufio.Reader, reply func(ctrlResp), a putArgs) {
	path := expandHome(a.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		reply(ctrlResp{Err: err.Error()})
		return
	}
	if a.Delta { // patch the existing file in place
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		defer f.Close()
		have := int64(0)
		if st, err := f.Stat(); err == nil {
			have = min(st.Size(), a.Size)
		}
		sums, err := blockSums(f, have)
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true, Delta: true, Sums: sums})
		n, err := deltaRecv(r, f, a.Size, nil)
		if err != nil {
			reply(ctrlResp{Err: err.Error(), Sent: n})
			return
		}
		reply(ctrlResp{OK: true, N: a.Size, Sent: n})
		return
	}
	f, err := os.Create(path)
	if err != nil {
		reply(ctrlResp{Err: err.Error()})
		return
	}
	defer f.Close()
	reply(ctrlResp{OK: true}) // ready; sender starts streaming
	n, err := io.CopyN(f, r, a.Size)
	if err != nil {
		reply(ctrlResp{Err: err.Error(), N: n})
		return
	}
	reply(ctrlResp{OK: true, N: n})
}

// sendFile (op "get") streams an explicit path back to the requester: a status
// with the size, then the raw bytes.
func sendFile(c net.Conn, reply func(ctrlResp), a getArgs) {
	f, err := os.Open(expandHome(a.Path))
	if err != nil {
		reply(ctrlResp{Err: err.Error()})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		reply(ctrlResp{Err: "not a regular file"})
		return
	}
	if a.Delta {
		reply(ctrlResp{OK: true, N: st.Size(), Delta: true})
		deltaSend(c, f, st.Size(), a.Sums, nil)
		return
	}
	reply(ctrlResp{OK: true, N: st.Size()})
	io.Copy(c, f)
}

func runExec(a execArgs, from string) ctrlResp {
	if a.Line == "" {
		return ctrlResp{Err: "empty command"}
	}
	d := time.Duration(a.Timeout) * time.Second
	if d == 0 {
		d = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	id := registerJob(cancel, jobInfo{From: from, Line: a.Line, Started: time.Now()})
	defer unregisterJob(id)
	cmd := shellCommand(ctx, a.Line)
	cmd.Dir = a.Dir
	out, err := cmd.CombinedOutput()
	r := ctrlResp{OK: err == nil, Out: string(out)}
	if cmd.ProcessState != nil {
		r.Code = cmd.ProcessState.ExitCode()
	}
	if err != nil && r.Code == 0 {
		r.Err = err.Error() // couldn't start, or timed out
	}
	return r
}

func runLaunch(a launchArgs) ctrlResp {
	if a.App == "" {
		return ctrlResp{Err: "empty app"}
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", append([]string{"-a", a.App}, a.Args...)...)
	case "windows":
		cmd = exec.Command("cmd", append([]string{"/c", "start", "", a.App}, a.Args...)...)
	default:
		cmd = exec.Command(a.App, a.Args...)
	}
	if err := cmd.Start(); err != nil {
		return ctrlResp{Err: err.Error()}
	}
	pid := cmd.Process.Pid
	go cmd.Wait() // reap; the app keeps running on its own
	return ctrlResp{OK: true, Out: fmt.Sprintf("launched %s (pid %d)", a.App, pid)}
}

// callControl sends a control request to p and returns its reply. Used by the
// MCP tool handlers on the gateway machine.
func callControl(p *peer, op string, data any) (ctrlResp, error) {
	return request(p, "control", op, data)
}

// request sends one header{Type: typ} request to p and returns its reply.
func request(p *peer, typ, op string, data any) (ctrlResp, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return ctrlResp{}, err
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		return ctrlResp{}, err
	}
	defer c.Close()
	h := header{Type: typ, From: myName(), Op: op, Pass: remotePass(), Data: raw}
	if err := json.NewEncoder(c).Encode(h); err != nil {
		return ctrlResp{}, err
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Minute))
	var r ctrlResp
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return ctrlResp{}, err
	}
	return r, nil
}

// putFile streams a local file to p with control op "put" (written at remote)
// or "update" (installed as p's new LANdrop binary).
func putFile(p *peer, op, local, remote string) (ctrlResp, error) {
	f, err := os.Open(local)
	if err != nil {
		return ctrlResp{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ctrlResp{}, err
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		return ctrlResp{}, err
	}
	defer c.Close()
	raw, _ := json.Marshal(putArgs{Path: remote, Size: st.Size(), Delta: op == "put"})
	h := header{Type: "control", From: myName(), Op: op, Pass: remotePass(), Data: raw}
	if err := json.NewEncoder(c).Encode(h); err != nil {
		return ctrlResp{}, err
	}
	dec := json.NewDecoder(c)
	var ack ctrlResp
	if err := dec.Decode(&ack); err != nil {
		return ctrlResp{}, err
	}
	if !ack.OK {
		return ack, nil
	}
	if ack.Delta {
		if _, err := deltaSend(c, f, st.Size(), ack.Sums, nil); err != nil {
			return ctrlResp{}, err
		}
	} else if _, err := io.Copy(c, f); err != nil {
		return ctrlResp{}, err
	}
	var done ctrlResp
	if err := dec.Decode(&done); err != nil {
		return ctrlResp{}, err
	}
	return done, nil
}

// getFile pulls remote from p and writes it to the local path.
func getFile(p *peer, remote, local string) (ctrlResp, error) {
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return ctrlResp{}, err
	}
	f, err := os.OpenFile(local, os.O_RDWR|os.O_CREATE, 0o644) // patched in place
	if err != nil {
		return ctrlResp{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ctrlResp{}, err
	}
	sums, err := blockSums(f, st.Size())
	if err != nil {
		return ctrlResp{}, err
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		return ctrlResp{}, err
	}
	defer c.Close()
	raw, _ := json.Marshal(getArgs{Path: remote, Delta: true, Sums: sums})
	h := header{Type: "control", From: myName(), Op: "get", Pass: remotePass(), Data: raw}
	if err := json.NewEncoder(c).Encode(h); err != nil {
		return ctrlResp{}, err
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Minute))
	dec := json.NewDecoder(c)
	var resp ctrlResp
	if err := dec.Decode(&resp); err != nil {
		return ctrlResp{}, err
	}
	if !resp.OK {
		return resp, nil
	}
	// Bytes the decoder read past the JSON status are the start of the file.
	src := io.MultiReader(dec.Buffered(), c)
	if resp.Delta {
		n, err := deltaRecv(src, f, resp.N, nil)
		if err != nil {
			return ctrlResp{}, err
		}
		return ctrlResp{OK: true, N: resp.N, Sent: n}, nil
	}
	// peer without delta copy: plain full copy
	if err := f.Truncate(0); err != nil {
		return ctrlResp{}, err
	}
	n, err := io.CopyN(f, src, resp.N)
	if err != nil {
		return ctrlResp{}, err
	}
	return ctrlResp{OK: true, N: n}, nil
}

// findPeer resolves an agent-supplied identifier (peer ID or display name) to a
// live peer. Name match is a convenience; ID is exact.
func findPeer(id string) (*peer, error) {
	mu.Lock()
	defer mu.Unlock()
	if p, ok := peers[id]; ok {
		return p, nil
	}
	for _, p := range peers {
		if p.Name == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no online peer with id or name %q", id)
}
