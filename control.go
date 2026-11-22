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

	"fyne.io/fyne/v2"
)

type execArgs struct {
	Line    string    `json:"line,omitempty"`    // run through Shell
	Shell   execShell `json:"shell,omitempty"`   // "" = platform default (cmd on Windows, sh on macOS)
	Argv    []string  `json:"argv,omitempty"`    // instead of Line: run argv[0] with these arguments, no shell
	Dir     string    `json:"dir,omitempty"`     // working directory
	Timeout int       `json:"timeout,omitempty"` // seconds; 0 => 60
}

// command builds the process for a: argv directly, or Line through its shell.
// cleanup runs after the process has exited.
func (a execArgs) command(ctx context.Context) (cmd *exec.Cmd, cleanup func(), err error) {
	switch {
	case len(a.Argv) > 0 && a.Line != "":
		return nil, nil, fmt.Errorf("give line or argv, not both")
	case len(a.Argv) > 0:
		cmd := exec.CommandContext(ctx, a.Argv[0], a.Argv[1:]...)
		hideWindow(cmd)
		return cmd, func() {}, nil
	case a.Line == "":
		return nil, nil, fmt.Errorf("empty command")
	}
	return shellCommand(ctx, a.Shell, a.Line)
}

// label is the command as shown in status and the log.
func (a execArgs) label() string {
	if len(a.Argv) > 0 {
		b, _ := json.Marshal(a.Argv)
		return string(b)
	}
	return a.Line
}

type launchArgs struct {
	App  string   `json:"app"`
	Args []string `json:"args,omitempty"`
}

type inputArgs struct {
	Text string `json:"text,omitempty"` // literal text to type
	Key  string `json:"key,omitempty"`  // one key or chord, e.g. "enter", "cmd+c"
	// Mouse, done before Text/Key: at X, Y (0..1 across the primary display).
	Mouse  mouseAction `json:"mouse,omitempty"`
	X      float64     `json:"x,omitempty"`
	Y      float64     `json:"y,omitempty"`
	Button string      `json:"button,omitempty"` // left (default), right, middle
	DX     float32     `json:"dx,omitempty"`     // scroll amount, in screen-sharing scroll units
	DY     float32     `json:"dy,omitempty"`
}

type mouseAction string

// mouseSteps is the screen-sharing event sequence each mouse action performs.
var mouseSteps = map[mouseAction][]evKind{
	"move":   {evMove},
	"down":   {evMove, evDown},
	"up":     {evMove, evUp},
	"click":  {evMove, evDown, evUp},
	"double": {evMove, evDown, evUp, evDown, evUp},
	"scroll": {evMove, evScroll},
}

var buttonNames = map[string]mouseButton{"": btnLeft, "left": btnLeft, "right": btnRight, "middle": btnMiddle}

// agentInput injects the agent's mouse actions. One injector for all
// requests, so a "down" in one call and a "move" in the next make a drag.
var agentInput struct {
	sync.Mutex
	injector
}

func mouseInput(a inputArgs) error {
	steps, ok := mouseSteps[a.Mouse]
	if !ok {
		return fmt.Errorf("unknown mouse action %q", a.Mouse)
	}
	b, ok := buttonNames[a.Button]
	if !ok {
		return fmt.Errorf("unknown mouse button %q", a.Button)
	}
	if a.X < 0 || a.X > 1 || a.Y < 0 || a.Y > 1 {
		return fmt.Errorf("x and y must be within 0..1")
	}
	if err := inputPermission(); err != nil {
		return err
	}
	agentInput.Lock()
	defer agentInput.Unlock()
	for _, k := range steps {
		e := remoteEvent{Kind: k, X: a.X, Y: a.Y, Button: b}
		if k == evScroll {
			e.DX, e.DY = a.DX, a.DY
		}
		if err := agentInput.inject(e); err != nil {
			return err
		}
	}
	return nil
}

type clipArgs struct {
	Text *string `json:"text,omitempty"` // set the clipboard to this first
}

// clipboard optionally sets this machine's text clipboard and returns it.
func clipboard(a clipArgs) (string, error) {
	if !gui {
		return "", fmt.Errorf("no clipboard without the LANdrop window")
	}
	if a.Text != nil {
		fyne.DoAndWait(func() { fyne.CurrentApp().Clipboard().SetContent(*a.Text) })
	}
	return readClipboard(), nil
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
	// Folder sync: files copied (N is their total size) and entries removed.
	Files   int `json:"files,omitempty"`
	Removed int `json:"removed,omitempty"`
	// For list: whether the path exists, is a folder, and the tree below it.
	Exists  bool        `json:"exists,omitempty"`
	IsDir   bool        `json:"is_dir,omitempty"`
	Entries []scanEntry `json:"entries,omitempty"`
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
		var err error
		if a.Mouse != "" {
			err = mouseInput(a)
		}
		if err == nil && (a.Text != "" || a.Key != "" || a.Mouse == "") {
			err = sendInput(a)
		}
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true})
	case "clipboard":
		var a clipArgs
		json.Unmarshal(h.Data, &a)
		text, err := clipboard(a)
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true, Out: text})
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
		recvFile(c, r, reply, a, h.From)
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
		sendFile(c, reply, a, h.From)
	case "scan":
		var a scanArgs
		json.Unmarshal(h.Data, &a)
		exists, isDir, entries, err := scanTree(a.Path)
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		if !isDir && len(entries) == 1 { // a file: its size, no entries
			reply(ctrlResp{OK: true, Exists: exists, N: entries[0].Size})
			return
		}
		reply(ctrlResp{OK: true, Exists: exists, IsDir: isDir, Entries: entries})
	case "prepare":
		var a prepareArgs
		json.Unmarshal(h.Data, &a)
		if err := prepareTree(a); err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		if len(a.Remove) > 0 {
			appendFileLog("mirror from "+h.From+" removed in ", expandHome(a.Root), fmt.Sprintf(": %d entries", len(a.Remove)))
		}
		reply(ctrlResp{OK: true})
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
func recvFile(c net.Conn, r *bufio.Reader, reply func(ctrlResp), a putArgs, from string) {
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
		pr := newProgress(f, c, receiving, filepath.Base(path), path, from, 0, a.Size)
		defer pr.done()
		n, err := deltaRecv(r, f, a.Size, pr)
		if err != nil {
			reply(ctrlResp{Err: err.Error(), Sent: n})
			return
		}
		logCopied("received ", path, " from ", from, a.Size, n)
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
	pr := newProgress(f, c, receiving, filepath.Base(path), path, from, 0, a.Size)
	defer pr.done()
	n, err := io.CopyN(pr, r, a.Size)
	if err != nil {
		reply(ctrlResp{Err: err.Error(), N: n})
		return
	}
	logCopied("received ", path, " from ", from, a.Size, n)
	reply(ctrlResp{OK: true, N: n})
}

// logCopied logs a file this side received or served for a push/pull, with a
// link. Files already identical (nothing crossed the network) are not logged,
// so re-syncing a large folder does not flood the log.
func logCopied(verb, path, dir, peer string, size, sent int64) {
	if sent == 0 && size > 0 {
		return
	}
	appendFileLog(verb, path, fmt.Sprintf("%s%s (%s, %s sent)", dir, peer, humanBytes(float64(size)), humanBytes(float64(sent))))
}

// sendFile (op "get") streams an explicit path back to the requester: a status
// with the size, then the raw bytes.
func sendFile(c net.Conn, reply func(ctrlResp), a getArgs, to string) {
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
	pr := newProgress(c, c, sending, filepath.Base(f.Name()), f.Name(), to, 0, st.Size())
	defer pr.done()
	if a.Delta {
		reply(ctrlResp{OK: true, N: st.Size(), Delta: true})
		if n, err := deltaSend(c, f, st.Size(), a.Sums, pr); err == nil {
			logCopied("sent ", f.Name(), " to ", to, st.Size(), n)
		}
		return
	}
	reply(ctrlResp{OK: true, N: st.Size()})
	if n, err := io.Copy(pr, f); err == nil {
		logCopied("sent ", f.Name(), " to ", to, st.Size(), n)
	}
}

func runExec(a execArgs, from string) ctrlResp {
	d := time.Duration(a.Timeout) * time.Second
	if d == 0 {
		d = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	cmd, cleanup, err := a.command(ctx)
	if err != nil {
		return ctrlResp{Err: err.Error()}
	}
	defer cleanup()
	id := registerJob(cancel, jobInfo{From: from, Line: a.label(), Started: time.Now()})
	defer unregisterJob(id)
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
// or "update" (installed as p's new LANdrop binary), counting on pr (may be nil).
func putFile(p *peer, op, local, remote string, pr *progress) (ctrlResp, error) {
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
	pr.setConn(c)
	defer pr.setConn(nil)
	if ack.Delta {
		if _, err := deltaSend(c, f, st.Size(), ack.Sums, pr); err != nil {
			return ctrlResp{}, err
		}
	} else if _, err := io.Copy(countingWriter{c, pr}, f); err != nil {
		return ctrlResp{}, err
	}
	var done ctrlResp
	if err := dec.Decode(&done); err != nil {
		return ctrlResp{}, err
	}
	return done, nil
}

// getFile pulls remote from p and writes it to the local path, counting on pr
// (may be nil).
func getFile(p *peer, remote, local string, pr *progress) (ctrlResp, error) {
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
	pr.setConn(c)
	defer pr.setConn(nil)
	// Bytes the decoder read past the JSON status are the start of the file.
	src := io.MultiReader(dec.Buffered(), c)
	if resp.Delta {
		n, err := deltaRecv(src, f, resp.N, pr)
		if err != nil {
			return ctrlResp{}, err
		}
		return ctrlResp{OK: true, N: resp.N, Sent: n}, nil
	}
	// peer without delta copy: plain full copy
	if err := f.Truncate(0); err != nil {
		return ctrlResp{}, err
	}
	n, err := io.CopyN(countingWriter{f, pr}, src, resp.N)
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
