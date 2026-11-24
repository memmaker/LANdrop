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
	// Window: X, Y are pixels inside this window instead of display fractions.
	Window  windowID    `json:"window,omitempty"`
	DelayMs int         `json:"delay_ms,omitempty"` // as a step: wait this long first
	Steps   []inputArgs `json:"steps,omitempty"`    // a script: run these in order instead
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
	areaArgs         // display (0 = primary) or window, optional rect inside it
	Zoom     float64 `json:"zoom,omitempty"` // scale of the returned image; 0 = 1
}

type logArgs struct {
	Lines int `json:"lines,omitempty"` // newest n lines; 0 => all kept
}

// updateArgs announces a LANdrop binary of Size bytes (op "update").
type updateArgs struct {
	Size int64 `json:"size"`
}

// writeReply sends a reply (a control response or a file offer) as one bare
// JSON value, without json.Encoder's trailing newline: a binary stream often
// follows a reply, and the reader's json.Decoder would leave a newline in
// front of it. Requests (headers) are newline-terminated lines instead,
// because handle reads them with ReadBytes('\n'). Every reply goes through here.
func writeReply(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// ctrlResp is the reply to any control request.
type ctrlResp struct {
	OK   bool   `json:"ok"`
	Err  string `json:"err,omitempty"`
	Out  string `json:"out,omitempty"`
	Code int    `json:"code"`
	N    int64  `json:"n,omitempty"`    // byte count of a push/pull source
	Sent int64  `json:"sent,omitempty"` // file bytes that crossed the network (delta copy)
	// push/pull: files compared or copied, files skipped by the quick check,
	// entries removed (mirror).
	Files   int `json:"files,omitempty"`
	Skipped int `json:"skipped,omitempty"`
	Removed int `json:"removed,omitempty"`
	// For list: whether the path exists, is a folder, and the tree below it.
	Exists  bool         `json:"exists,omitempty"`
	IsDir   bool         `json:"is_dir,omitempty"`
	Entries []scanEntry  `json:"entries,omitempty"`
	Img     []byte       `json:"img,omitempty"`     // PNG, for screenshot (JSON-encoded as base64)
	Stat    *status      `json:"stat,omitempty"`    // for status
	Log     []string     `json:"log,omitempty"`     // for log
	Free    uint64       `json:"free,omitempty"`    // for a disk request
	Windows []windowInfo `json:"windows,omitempty"` // for windows
	Colors  *areaColor   `json:"colors,omitempty"`  // for area_color
	Wait    *waitResult  `json:"wait,omitempty"`    // for wait_area
}

// handleDisk answers a "disk" request: the bytes left where received files
// land. It needs no passphrase; it only tells whether a transfer would fit.
func handleDisk(c net.Conn) {
	free, err := freeBytes(downloadsDir())
	resp := ctrlResp{OK: err == nil, Free: free}
	if err != nil {
		resp.Err = err.Error()
	}
	if err := writeReply(c, resp); err != nil {
		appendLog("disk reply: " + err.Error())
	}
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
	reply := func(resp ctrlResp) {
		if err := writeReply(c, resp); err != nil {
			appendLog("reply to " + h.From + ": " + err.Error())
		}
	}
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
	if resp, ok := runOp(h.Op, h.Data, h.From); ok {
		reply(resp)
		return
	}
	switch h.Op {
	case "screen":
		reply(ctrlResp{OK: true})
		serveScreen(c, r, h.From, remoteAllowed)
	case string(opPushFiles):
		var a sessionArgs
		json.Unmarshal(h.Data, &a)
		reply(ctrlResp{OK: true}) // session open; files follow
		serveIncoming(c, r, a, h.From)
	case string(opPullFiles):
		var a sessionArgs
		json.Unmarshal(h.Data, &a)
		reply(ctrlResp{OK: true})
		serveOutgoing(c, r, a, h.From)
	case "update":
		var a updateArgs
		json.Unmarshal(h.Data, &a)
		reply(ctrlResp{OK: true}) // ready; sender starts streaming
		if err := installUpdate(r, a.Size); err != nil {
			reply(ctrlResp{Err: err.Error()})
			return
		}
		reply(ctrlResp{OK: true, N: a.Size})
		restartSoon()
	case "scan":
		var a scanArgs
		json.Unmarshal(h.Data, &a)
		exists, isDir, entries, err := scanTree(a.Path)
		if err != nil {
			reply(ctrlResp{Err: err.Error()})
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

// runOp runs a request that is answered by one reply. ok is false for ops that
// stream (sessions, updates), which handleControl serves on the connection.
// The MCP gateway calls it directly for this machine, past the remote-control gate.
func runOp(op string, data json.RawMessage, from string) (resp ctrlResp, ok bool) {
	switch op {
	case "exec":
		var a execArgs
		json.Unmarshal(data, &a)
		return runExec(a, from), true
	case "launch":
		var a launchArgs
		json.Unmarshal(data, &a)
		return runLaunch(a), true
	case "screenshot":
		var a screenshotArgs
		json.Unmarshal(data, &a)
		png, err := captureArea(a)
		if err != nil {
			return ctrlResp{Err: err.Error()}, true
		}
		return ctrlResp{OK: true, Img: png}, true
	case "input":
		var a inputArgs
		json.Unmarshal(data, &a)
		if err := runInput(a); err != nil {
			return ctrlResp{Err: err.Error()}, true
		}
		return ctrlResp{OK: true}, true
	case "windows":
		var a windowsArgs
		json.Unmarshal(data, &a)
		ws, err := runWindows(a)
		if err != nil {
			return ctrlResp{Err: err.Error()}, true
		}
		return ctrlResp{OK: true, Windows: ws}, true
	case "area_color":
		var a areaArgs
		json.Unmarshal(data, &a)
		img, err := a.capture()
		if err != nil {
			return ctrlResp{Err: err.Error()}, true
		}
		c := colorsOf(img)
		return ctrlResp{OK: true, Colors: &c}, true
	case "wait_area":
		var a waitArgs
		json.Unmarshal(data, &a)
		w, err := runWait(a)
		if err != nil {
			return ctrlResp{Err: err.Error()}, true
		}
		return ctrlResp{OK: true, Wait: &w}, true
	case "clipboard":
		var a clipArgs
		json.Unmarshal(data, &a)
		text, err := clipboard(a)
		if err != nil {
			return ctrlResp{Err: err.Error()}, true
		}
		return ctrlResp{OK: true, Out: text}, true
	case "status":
		s := snapshot()
		return ctrlResp{OK: true, Stat: &s}, true
	case "log":
		var a logArgs
		json.Unmarshal(data, &a)
		return ctrlResp{OK: true, Log: lastLog(a.Lines)}, true
	}
	return ctrlResp{}, false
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

// logCopied logs a file this side received or served for a push/pull, with a
// link. Files already identical (nothing crossed the network) are not logged,
// so re-syncing a large folder does not flood the log.
func logCopied(verb, path, dir, peer string, size, sent int64) {
	if sent == 0 && size > 0 {
		return
	}
	appendFileLog(verb, path, fmt.Sprintf("%s%s (%s, %s sent)", dir, peer, humanBytes(float64(size)), humanBytes(float64(sent))))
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
// A nil p is this machine: the op runs in process.
func callControl(p *peer, op string, data any) (ctrlResp, error) {
	if p == nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return ctrlResp{}, err
		}
		if r, ok := runOp(op, raw, myName()); ok {
			return r, nil
		}
		return ctrlResp{}, fmt.Errorf("%s cannot run on this machine", op)
	}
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

// sendUpdate streams a local LANdrop binary to p, which installs it and restarts.
func sendUpdate(p *peer, local string) (ctrlResp, error) {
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
	raw, _ := json.Marshal(updateArgs{Size: st.Size()})
	h := header{Type: "control", From: myName(), Op: "update", Pass: remotePass(), Data: raw}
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
	if _, err := io.Copy(c, f); err != nil {
		return ctrlResp{}, err
	}
	var done ctrlResp
	if err := dec.Decode(&done); err != nil {
		return ctrlResp{}, err
	}
	return done, nil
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
