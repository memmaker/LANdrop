// MCP gateway: the running app serves an MCP server on 127.0.0.1 so a local LLM
// agent can drive peers on the LAN. It binds to localhost only; it is never
// reachable from the network. Each tool forwards to a peer as a control request.
package main

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpAddr = "127.0.0.1:7788"

type peerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"`
	Link string `json:"link" jsonschema:"medium LANdrop uses to reach the peer: wired or wireless; switches to wired by itself while a cable path is up"`
}

type diskOut struct {
	Free uint64 `json:"free_bytes"`
}

type execIn struct {
	targetIn
	Line    string    `json:"line,omitempty" jsonschema:"command line, run through shell; passed verbatim"`
	Shell   execShell `json:"shell,omitempty" jsonschema:"shell for line. Windows: cmd (default), powershell, pwsh. macOS: sh (default), zsh, bash, pwsh. PowerShell runs line as a script file, so quotes, pipes and multiple lines are safe"`
	Argv    []string  `json:"argv,omitempty" jsonschema:"instead of line: program and arguments, run without any shell (no quoting needed)"`
	Dir     string    `json:"dir,omitempty" jsonschema:"working directory"`
	Timeout int       `json:"timeout,omitempty" jsonschema:"timeout in seconds (default 60)"`
}

type launchIn struct {
	targetIn
	App  string   `json:"app" jsonschema:"application to open (name or path)"`
	Args []string `json:"args,omitempty" jsonschema:"arguments passed to the application"`
}

type screenshotIn struct {
	localTargetIn
	areaArgs
	Zoom float64 `json:"zoom,omitempty" jsonschema:"scale the returned image, e.g. 2 to enlarge a small rect, 0.5 to shrink; up to 8; default 1. Coordinates stay in unscaled pixels"`
}

type windowsIn struct {
	localTargetIn
	windowsArgs
}

type areaIn struct {
	localTargetIn
	areaArgs
}

type waitIn struct {
	localTargetIn
	waitArgs
}

// inputStep is one mouse and/or keyboard action of send_input.
type inputStep struct {
	Text    string      `json:"text,omitempty" jsonschema:"literal text to type"`
	Key     string      `json:"key,omitempty" jsonschema:"one key or chord, e.g. enter, tab, cmd+c, ctrl+shift+t"`
	Mouse   mouseAction `json:"mouse,omitempty" jsonschema:"mouse action, done before text/key: move, click, double, down, up (down, move..., up = drag), scroll"`
	X       float64     `json:"x,omitempty" jsonschema:"pointer x: 0..1 across the primary display (screenshot width fraction), or with window, pixels from the window's left edge (as in a screenshot of that window)"`
	Y       float64     `json:"y,omitempty" jsonschema:"pointer y: 0..1 down the primary display, or with window, pixels from the window's top edge"`
	Window  windowID    `json:"window,omitempty" jsonschema:"window id from the windows tool; makes x and y pixels inside it. The window must be on the primary display"`
	Button  string      `json:"button,omitempty" jsonschema:"left (default), right or middle"`
	DX      float32     `json:"dx,omitempty" jsonschema:"horizontal scroll for mouse=scroll, about 10 per wheel notch"`
	DY      float32     `json:"dy,omitempty" jsonschema:"vertical scroll for mouse=scroll, about 10 per wheel notch; positive scrolls up"`
	DelayMs int         `json:"delay_ms,omitempty" jsonschema:"in steps: milliseconds to wait before this step, up to 60000; a step with only a delay just waits"`
}

func (s inputStep) args() inputArgs {
	return inputArgs{Text: s.Text, Key: s.Key, Mouse: s.Mouse, X: s.X, Y: s.Y, Window: s.Window, Button: s.Button, DX: s.DX, DY: s.DY, DelayMs: s.DelayMs}
}

type inputIn struct {
	localTargetIn
	inputStep
	Steps []inputStep `json:"steps,omitempty" jsonschema:"a script: these steps run in order on the machine, each after its delay_ms, instead of the single action; stops at the first failing step. Any step can be a mouse action, so clicks chain like keys, e.g. [{mouse: click, x, y}, {delay_ms: 300, mouse: click, x, y}, {key: enter}]"`
}

type clipIn struct {
	localTargetIn
	Text *string `json:"text,omitempty" jsonschema:"if given, set the clipboard to this text first"`
}

type peerIn struct {
	targetIn
}

type updateIn struct {
	targetIn
	Local string `json:"local" jsonschema:"path on this (gateway) machine of the new LANdrop binary for the peer's OS"`
}

type putIn struct {
	targetIn
	Local  string `json:"local" jsonschema:"source file or folder on this (gateway) machine"`
	Remote string `json:"remote" jsonschema:"destination file or folder path on the peer (~ allowed)"`
	syncIn
}

type getIn struct {
	targetIn
	Remote string `json:"remote" jsonschema:"source file or folder on the peer (~ allowed)"`
	Local  string `json:"local" jsonschema:"destination file or folder path on this (gateway) machine"`
	syncIn
}

// syncIn are the options push and pull share.
type syncIn struct {
	Mode        syncMode `json:"mode,omitempty" jsonschema:"for a folder: additive (default) creates and updates, never removes; mirror also removes what the source lacks, leaving an exact copy"`
	Checksum    bool     `json:"checksum,omitempty" jsonschema:"compare every file by block hash even when size and modification time match (slower; reads every file on both sides)"`
	Connections int      `json:"connections,omitempty" jsonschema:"parallel connections, 1 to 16; default 4; 1 = one file at a time"`
}

func (in syncIn) opts() syncOpts {
	return syncOpts{Mode: cmp.Or(in.Mode, syncAdditive), Checksum: in.Checksum, Conns: cmp.Or(in.Connections, defaultConns)}
}

type statusIn struct {
	localTargetIn
}

type logIn struct {
	localTargetIn
	Lines int `json:"lines,omitempty" jsonschema:"newest n lines (default 50, 0 = default)"`
}

type logOut struct {
	Lines []string `json:"lines"`
}

type hotspotIn struct {
	On   bool   `json:"on" jsonschema:"true = move the LAN to hotspot mode, false = back to router mode"`
	Host string `json:"host,omitempty" jsonschema:"peer id or display name of the machine that should host; empty = this (gateway) machine if it can, else the first peer that can"`
}

type sendIn struct {
	targetIn
	Local string `json:"local" jsonschema:"file path on this (gateway) machine"`
}

// defaultLogLines is how many log lines the log tool returns when not told.
const defaultLogLines = 50

// targetIn names the peers a tool acts on; one peer is a list of one.
type targetIn struct {
	Peers []string `json:"peers" jsonschema:"peer ids or display names from list_peers; the tool runs on each in parallel and replies with one result per peer, in this order"`
}

// localTargetIn is targetIn for tools that can also act on this machine.
type localTargetIn struct {
	Peers []string `json:"peers,omitempty" jsonschema:"peer ids or display names from list_peers, and/or this machine's own name; the tool runs on each in parallel and replies with one result per machine, in this order. Empty = this (gateway) machine only"`
}

type targeted interface{ targetList() targetIn }

func (t targetIn) targetList() targetIn { return t }

// targetList of a localTargetIn: empty means this machine, named as such.
func (t localTargetIn) targetList() targetIn {
	if len(t.Peers) == 0 {
		return targetIn{Peers: []string{myName()}}
	}
	return targetIn(t)
}

// peerResult is one machine's outcome: Result on success, Error otherwise.
type peerResult[T any] struct {
	Peer   string `json:"peer"`
	Result *T     `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

type peersOut[T any] struct {
	Results []peerResult[T] `json:"results"`
}

// resolveTargets looks up every named machine; a nil entry is this machine.
// One unknown name fails the whole call before anything runs.
func resolveTargets(t targetIn) ([]*peer, error) {
	if len(t.Peers) == 0 {
		return nil, fmt.Errorf("peers: name at least one peer")
	}
	out := make([]*peer, 0, len(t.Peers))
	for _, n := range t.Peers {
		if isSelf(n) {
			out = append(out, nil)
			continue
		}
		p, err := findPeer(n)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func isSelf(n string) bool { mu.Lock(); defer mu.Unlock(); return n == self.ID || n == self.Name }

// fanOut runs f on every target at once; results keep the targets' order.
func fanOut[T any](targets []*peer, f func(*peer) (T, error)) peersOut[T] {
	res := make([]peerResult[T], len(targets))
	var wg sync.WaitGroup
	for i, p := range targets {
		wg.Go(func() {
			res[i].Peer = myName()
			if p != nil {
				res[i].Peer = p.Name
			}
			r, err := f(p)
			if err != nil {
				res[i].Error = err.Error()
				return
			}
			res[i].Result = &r
		})
	}
	wg.Wait()
	return peersOut[T]{Results: res}
}

// addPeersTool registers a tool that runs f on each target machine. f gets a
// nil peer for this machine, which only localTargetIn tools can name.
func addPeersTool[In targeted, T any](s *mcp.Server, t *mcp.Tool, f func(In, *peer) (T, error)) {
	mcp.AddTool(s, t, func(_ context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, peersOut[T], error) {
		targets, err := resolveTargets(in.targetList())
		if err != nil {
			return nil, peersOut[T]{}, err
		}
		if _, local := any(in).(interface{ localOK() }); !local && slices.Contains(targets, nil) {
			return nil, peersOut[T]{}, fmt.Errorf("peers: this tool acts on remote peers only, not on this machine")
		}
		return nil, fanOut(targets, func(p *peer) (T, error) { return f(in, p) }), nil
	})
}

func (localTargetIn) localOK() {}

// okControl is callControl with a refused request (ok=false) turned into an error.
func okControl(p *peer, cmd string, args any) (ctrlResp, error) {
	r, err := callControl(p, cmd, args)
	if err == nil && !r.OK {
		err = fmt.Errorf("%s", r.Err)
	}
	return r, err
}

type listOut struct {
	Peers []peerInfo `json:"peers"`
}

// startMCP runs the MCP HTTP server (localhost only).
// mcpBindTries is how many seconds startMCP waits for the port to free up.
const mcpBindTries = 30

func startMCP() {
	s := newMCPServer()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	// After a self-update the previous instance may still hold the port for a
	// moment, so keep trying before giving up.
	var ln net.Listener
	var err error
	for range mcpBindTries {
		if ln, err = net.Listen("tcp", mcpAddr); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		appendLog("MCP server error: " + err.Error())
		return
	}
	appendLog("MCP server on http://" + mcpAddr + " (localhost only)")
	if err := http.Serve(ln, handler); err != nil {
		appendLog("MCP server error: " + err.Error())
	}
}

// mcpInstructions is what every MCP client is told about the server as a whole.
const mcpInstructions = `LANdrop drives the LANdrop machines on this LAN. This machine is the gateway; list_peers lists the others (not this one).

Targets: every tool that acts on machines takes peers, a list of peer names (or ids, which change on every restart) from list_peers; there is no "all" option. Tools that can also act on this machine (status, log, disk_free, clipboard, screenshot, send_input, windows, area_color, wait_area, open_screen) accept its own name, and an empty peers list means this machine only. The tool runs on all named machines in parallel and replies {"results": [{"peer", "result" | "error"}]} in the given order; one unknown name fails the whole call.

Access: a peer obeys only with Allow Remote Control on and the same passphrase as this machine. On this machine the tools run in process, without that gate.

GUI automation: windows finds a window (id, frame, state, focus). screenshot, area_color and wait_area work on a display, a window (window: id) or a rect inside either. Coordinates are screen pixels (macOS points) from the top-left of the primary display, the same units as a zoom-1 screenshot. send_input takes x, y as 0..1 fractions of the primary display, or with window as pixels inside it; steps runs a timed script of mouse, key and text actions on the machine. wait_area blocks until an area changes or turns a colour, so an agent can wait for the UI. macOS machines need Screen Recording (screenshots, window titles) and Accessibility (input).

Files: push and pull copy files or folders by delta and run detached (poll status for sync_jobs); send_file drops a file into a peer's Downloads. update_peer upgrades a peer's LANdrop in place.`

// newMCPServer builds the MCP server with every tool registered.
func newMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "landrop", Version: buildID()}, &mcp.ServerOptions{Instructions: mcpInstructions})

	mcp.AddTool(s, &mcp.Tool{Name: "list_peers",
		Description: "List LANdrop machines currently online on the LAN, with the address and medium (wired or wireless) used to reach each. A cable path, when up, is preferred over Wi-Fi automatically; transfers already running stay on the path they started on."},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listOut, error) {
			out := listOut{Peers: []peerInfo{}}
			for _, p := range sortedPeers() {
				out.Peers = append(out.Peers, peerInfo{ID: p.ID, Name: p.Name, Addr: p.Addr, Link: p.Link.String()})
			}
			return nil, out, nil
		})

	addPeersTool(s, &mcp.Tool{Name: "status",
		Description: "Report what a machine is doing right now: running file transfers with progress (drops, push and pull; a folder is one transfer), running exec jobs, the Wi-Fi mode (router, hotspot-host, hotspot-client), whether remote control is on, and the LANdrop build (git commit and time, marked dirty if built from uncommitted changes)."},
		func(_ statusIn, p *peer) (status, error) {
			if p == nil {
				return snapshot(), nil
			}
			r, err := okControl(p, "status", struct{}{})
			if err != nil {
				return status{}, err
			}
			return *r.Stat, nil
		})

	addPeersTool(s, &mcp.Tool{Name: "disk_free",
		Description: "Report the free disk space where a machine's received files land (its Downloads folder)."},
		func(_ statusIn, p *peer) (diskOut, error) {
			if p == nil {
				free, err := freeBytes(downloadsDir())
				return diskOut{Free: free}, err
			}
			free, err := peerFree(p)
			return diskOut{Free: free}, err
		})

	addPeersTool(s, &mcp.Tool{Name: "log",
		Description: "Read the newest lines of a machine's LANdrop log (the text in its window), oldest first."},
		func(in logIn, p *peer) (logOut, error) {
			n := cmp.Or(max(in.Lines, 0), defaultLogLines)
			if p == nil {
				return logOut{Lines: lastLog(n)}, nil
			}
			r, err := okControl(p, "log", logArgs{Lines: n})
			if err != nil {
				return logOut{}, err
			}
			if r.Log == nil {
				r.Log = []string{}
			}
			return logOut{Lines: r.Log}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "hotspot",
		Description: "Move every LANdrop machine onto a direct Wi-Fi link (on) or back to the router (off). The switch takes several seconds; poll status for wifi_mode. A Windows host keeps its router connection and shares its internet. A macOS host leaves the router: this machine is then offline to everything but the hotspot, including the internet, until hotspot mode is turned off."},
		func(_ context.Context, _ *mcp.CallToolRequest, in hotspotIn) (*mcp.CallToolResult, status, error) {
			if in.On == (currentMode() == wifiRouter) {
				var host *peer
				if in.On && in.Host != "" {
					p, err := findPeer(in.Host)
					if err != nil {
						return nil, status{}, err
					}
					host = p
				}
				if err := toggleHotspot(host); err != nil {
					return nil, status{}, err
				}
			}
			return nil, snapshot(), nil
		})

	addPeersTool(s, &mcp.Tool{Name: "send_file",
		Description: "Send a file to a peer's Downloads folder, like dropping it on the window: resumable by delta copy (only missing or changed blocks are sent), and it survives a Wi-Fi mode switch. Returns at once; poll status for progress."},
		func(in sendIn, p *peer) (status, error) {
			if st, err := os.Stat(in.Local); err != nil || !st.Mode().IsRegular() {
				return status{}, fmt.Errorf("not a regular file: %s", in.Local)
			}
			go sendPath(p, in.Local, filepath.Base(in.Local), time.Now().Format(xferLayout))
			return snapshot(), nil
		})

	addPeersTool(s, &mcp.Tool{Name: "exec",
		Description: "Run a command on a peer and return its combined output and exit code: line through a shell (cmd parses | & ^ itself; use shell=powershell for PowerShell pipelines) or argv without one. The peer must have remote control enabled and the matching passphrase."},
		func(in execIn, p *peer) (ctrlResp, error) {
			return callControl(p, "exec", execArgs{Line: in.Line, Shell: in.Shell, Argv: in.Argv, Dir: in.Dir, Timeout: in.Timeout})
		})

	addPeersTool(s, &mcp.Tool{Name: "launch_app",
		Description: "Open a desktop application on a peer. The peer must have remote control enabled and the matching passphrase."},
		func(in launchIn, p *peer) (ctrlResp, error) {
			return callControl(p, "launch", launchArgs{App: in.App, Args: in.Args})
		})

	mcp.AddTool(s, &mcp.Tool{Name: "screenshot",
		Description: "Capture a machine's screen, or one window, or a rectangle inside either, and return it as a PNG image, optionally zoomed. Image pixels are screen pixels (macOS points) at zoom 1, the same units the windows tool and window-relative send_input use. On macOS the machine needs the Screen Recording permission." + " One text item naming the peer precedes each image (or carries its error)."},
		func(_ context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, struct{}, error) {
			targets, err := resolveTargets(in.targetList())
			if err != nil {
				return nil, struct{}{}, err
			}
			shots := fanOut(targets, func(p *peer) ([]byte, error) {
				r, err := okControl(p, "screenshot", screenshotArgs{areaArgs: in.areaArgs, Zoom: in.Zoom})
				return r.Img, err
			})
			res := &mcp.CallToolResult{}
			for _, sh := range shots.Results {
				if sh.Error != "" {
					res.Content = append(res.Content, &mcp.TextContent{Text: sh.Peer + ": " + sh.Error})
					continue
				}
				res.Content = append(res.Content, &mcp.TextContent{Text: sh.Peer}, &mcp.ImageContent{Data: *sh.Result, MIMEType: "image/png"})
			}
			return res, struct{}{}, nil
		})

	addPeersTool(s, &mcp.Tool{Name: "send_input",
		Description: "Control a machine's mouse and keyboard: a mouse action at a position (move, click, double-click, button down/up for drags, scroll), then text to type and/or a key/chord. Positions are fractions 0..1 of the primary display (a screenshot pixel (px, py) of the whole display is x = px/width, y = py/height), or with window, pixels inside that window (as in its screenshot at zoom 1); either way the point must lie on the primary display. steps runs a whole script with delays on the machine itself, so the timing does not depend on the network; delays are minimums (on macOS each text/key step takes some 50 ms itself). On macOS the machine needs the Accessibility permission; on Windows LANdrop may need to run elevated."},
		func(in inputIn, p *peer) (ctrlResp, error) {
			a := in.inputStep.args()
			for _, s := range in.Steps {
				a.Steps = append(a.Steps, s.args())
			}
			return okControl(p, "input", a)
		})

	addPeersTool(s, &mcp.Tool{Name: "windows",
		Description: "List a machine's top-level windows, front to back: id (for the window parameter of screenshot, area_color, wait_area and send_input), title, app, pid, frame x/y/w/h in screen pixels (macOS points), state and whether it has focus. state is visible, minimized or maximized on Windows; visible or offscreen on macOS (offscreen = minimized, hidden or on another Space). On macOS titles need the Screen Recording permission. To check that a window is present, filter by title and test for an empty list."},
		func(in windowsIn, p *peer) ([]windowInfo, error) {
			r, err := okControl(p, "windows", in.windowsArgs)
			return r.Windows, err
		})

	addPeersTool(s, &mcp.Tool{Name: "area_color",
		Description: "Measure the colours of a screen area (display, window or a rectangle in either): dominant colour and the top 5 colours, each as #rrggbb with its share 0..1 of the pixels (pixels are grouped into buckets of 16 shades per channel; a bucket reports its pixels' mean), and the mean colour of the whole area."},
		func(in areaIn, p *peer) (areaColor, error) {
			r, err := okControl(p, "area_color", in.areaArgs)
			if r.Colors == nil {
				return areaColor{}, err
			}
			return *r.Colors, err
		})

	addPeersTool(s, &mcp.Tool{Name: "wait_area",
		Description: "Block until a screen area (display, window or a rectangle in either) changes or turns mostly a colour, then return; this is how to be alerted, e.g. until=color color=#00ff00 share=0.6 waits for a rectangle to go mostly green. The machine captures the area every interval_ms and compares locally, so nothing crosses the network until it returns. Returns met (false = timed out), after_ms, the last measured share and the area's colours (as area_color). The kill switch on the machine ends the wait."},
		func(in waitIn, p *peer) (waitResult, error) {
			r, err := okControl(p, "wait_area", in.waitArgs)
			if r.Wait == nil {
				return waitResult{}, err
			}
			return *r.Wait, err
		})

	addPeersTool(s, &mcp.Tool{Name: "clipboard",
		Description: "Read a machine's text clipboard, or set it first when text is given; returns the clipboard text in out."},
		func(in clipIn, p *peer) (ctrlResp, error) {
			if p == nil {
				text, err := clipboard(clipArgs{Text: in.Text})
				return ctrlResp{OK: err == nil, Out: text}, err
			}
			return callControl(p, "clipboard", clipArgs{Text: in.Text})
		})

	addPeersTool(s, &mcp.Tool{Name: "open_screen",
		Description: "Open a screen-sharing window on this machine showing a peer's screen (or this machine's own, in process and without needing remote control enabled, when peers is empty or names this machine) with full mouse and keyboard control and a shared clipboard, for the person at this machine (an agent uses screenshot and send_input instead). Several windows to different peers can be open; the focused one gets the keyboard. Returns at once; failures appear in the log."},
		func(_ localTargetIn, p *peer) (ctrlResp, error) {
			if !gui {
				return ctrlResp{}, fmt.Errorf("no window: LANdrop runs without its GUI")
			}
			go openScreen(p)
			return ctrlResp{OK: true}, nil
		})

	addPeersTool(s, &mcp.Tool{Name: "push",
		Description: "Copy a file or a whole folder from this machine to a peer at an explicit destination path. Delta copy: only 1 MiB blocks that differ from what is already there are sent, patched in place; re-running after an interruption resumes. For a folder, mode additive (default) never removes anything on the peer, mode mirror makes the peer folder an exact copy. A file whose destination has the same size and modification time (within 2 s) is skipped unless checksum is set; copied files get the source's modification time. Files go over `connections` parallel connections (default 4). A finished job's result: n = bytes of the source, sent = bytes that crossed the network, files = files compared or copied, skipped = files unchanged by size and time, removed = entries deleted (mirror). Symlinks are skipped. A lost connection is reopened at the peer's current address and the interrupted file resumes; a stall while the peer is still reachable (a slow disk on either side) is waited out for up to 2 minutes; slow disks and the reason for any dropped connection go to both machines' logs. Runs detached: the reply is the started job (id, state running); poll status (no peers = this machine) and find it in sync_jobs by id: state done with result, or failed with error. While files are copied, transfers shows the bytes moving."},
		func(in putIn, p *peer) (syncJob, error) {
			return startSync(p, sending, in.Local, in.Remote, func() (ctrlResp, error) { return push(p, in.Local, in.Remote, in.opts()) }), nil
		})

	addPeersTool(s, &mcp.Tool{Name: "update_peer",
		Description: "Replace a peer's LANdrop with the given binary and restart it in place (landrop.exe for a Windows peer, the landrop executable from LANdrop.app/Contents/MacOS for a Mac). The peer reappears in list_peers with a new id after a few seconds; until then the old instance may still answer, so check status build once the id has changed. Needs remote control and the passphrase on the peer."},
		func(in updateIn, p *peer) (ctrlResp, error) {
			return sendUpdate(p, in.Local)
		})

	addPeersTool(s, &mcp.Tool{Name: "pull",
		Description: "Copy a file or a whole folder from a peer to an explicit destination path on this machine. Delta copy: only blocks that differ from the local copy are fetched, patched in place; re-running after an interruption resumes. For a folder, mode additive (default) never removes anything here, mode mirror makes the local folder an exact copy. A file whose destination has the same size and modification time (within 2 s) is skipped unless checksum is set; copied files get the source's modification time. Files go over `connections` parallel connections (default 4). A finished job's result: n = bytes of the source, sent = bytes that crossed the network, files = files compared or copied, skipped = files unchanged by size and time, removed = entries deleted (mirror). Symlinks are skipped. A lost connection is reopened at the peer's current address and the interrupted file resumes; a stall while the peer is still reachable (a slow disk on either side) is waited out for up to 2 minutes; slow disks and the reason for any dropped connection go to both machines' logs. With several peers each one's copy goes to local/<peer name>, one job per peer. Runs detached: the reply is the started job (id, state running); poll status (no peers = this machine) and find it in sync_jobs by id: state done with result, or failed with error. While files are copied, transfers shows the bytes moving."},
		func(in getIn, p *peer) (syncJob, error) {
			local := in.Local
			if len(in.Peers) > 1 {
				local = filepath.Join(local, p.Name)
			}
			return startSync(p, receiving, local, in.Remote, func() (ctrlResp, error) { return pull(p, in.Remote, local, in.opts()) }), nil
		})

	return s
}
