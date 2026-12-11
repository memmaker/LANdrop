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
	Link string `json:"link" jsonschema:"medium LANdrop uses to reach the peer: wired or wireless; switches to wired by itself while a cable path is up and takes connections"`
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
	screenshotArgs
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

type readTextIn struct {
	localTargetIn
	readTextArgs
}

type waitWindowIn struct {
	localTargetIn
	waitWindowArgs
}

type inputIn struct {
	localTargetIn
	inputScript
}

type focusIn struct {
	localTargetIn
	focusArgs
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
	Lines int  `json:"lines,omitempty" jsonschema:"newest n lines (default 50, 0 = default)"`
	File  bool `json:"file,omitempty" jsonschema:"read the machine's log file instead of the window: it spans earlier runs and holds the panic or fatal error that ended a run, plus Fyne/GLFW errors"`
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

// addImagesTool registers a tool whose machines each return PNG images: one
// text item naming the machine (or carrying its error) precedes its images.
func addImagesTool[In targeted](s *mcp.Server, t *mcp.Tool, f func(In, *peer) ([][]byte, error)) {
	t.Description += " One text item naming the machine precedes its images (or carries its error)."
	mcp.AddTool(s, t, func(_ context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, struct{}, error) {
		targets, err := resolveTargets(in.targetList())
		if err != nil {
			return nil, struct{}{}, err
		}
		res := &mcp.CallToolResult{}
		for _, r := range fanOut(targets, func(p *peer) ([][]byte, error) { return f(in, p) }).Results {
			if r.Error != "" {
				res.Content = append(res.Content, &mcp.TextContent{Text: r.Peer + ": " + r.Error})
				continue
			}
			res.Content = append(res.Content, &mcp.TextContent{Text: r.Peer + ": ok"})
			for _, png := range *r.Result {
				res.Content = append(res.Content, &mcp.ImageContent{Data: png, MIMEType: "image/png"})
			}
		}
		return res, struct{}{}, nil
	})
}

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

Targets: every tool that acts on machines takes peers, a list of peer names (or ids, which change on every restart) from list_peers; there is no "all" option. Tools that can also act on this machine (status, log, disk_free, clipboard, screenshot, send_input, focus_window, windows, area_color, read_text, wait_area, wait_window, open_screen) accept its own name, and an empty peers list means this machine only. The tool runs on all named machines in parallel and replies {"results": [{"peer", "result" | "error"}]} in the given order; one unknown name fails the whole call.

Access: a peer obeys only with Allow Remote Control on and the same passphrase as this machine. On this machine the tools run in process, without that gate.

GUI automation: windows lists windows (id, pid, app, title, frame, state, focus, DPI scale, elevated). The other GUI tools take window as an object {id?, pid?, app?, title?} (app e.g. "GRW.exe", title a substring), looked up again on every call, so it survives restarts; the front-most shown match wins. screenshot, area_color, read_text and wait_area work on a display, a window or a rect inside either; a window is captured from its own pixels, even when covered. Coordinates are screen pixels (macOS points), in a window or display relative to its top-left, the units of a zoom-1 screenshot. focus_window raises and focuses a window (games take input only while focused) and reports when the OS refuses. send_input clicks at 0..1 fractions of a display or at pixels inside a window, sends keys as virtual keys or hardware scan codes (key_mode scan, for games) with down/up/hold, and steps runs a timed script on the machine, with screenshots in between. wait_area blocks until an area changes, turns a colour or shows/loses a text; wait_window until a window appears, goes or gets focus. Input into an elevated window needs LANdrop elevated too (status.elevated); on some Windows machines input from an unelevated LANdrop is dropped silently, so run LANdrop there from a logon scheduled task with highest privileges. macOS machines need Screen Recording (screenshots, window titles, OCR) and Accessibility (input).

Files: push and pull copy files or folders by delta and run detached (poll status for sync_jobs); send_file drops a file into a peer's Downloads.

Versions: status reports each machine's build (git commit and time, "dirty" if built from uncommitted changes). update_peer upgrades a peer's LANdrop in place (not this machine: rebuild and restart it yourself); after it, wait until list_peers shows the peer with a new id, then check status build.`

// newMCPServer builds the MCP server with every tool registered.
func newMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "landrop", Version: buildID()}, &mcp.ServerOptions{Instructions: mcpInstructions})

	mcp.AddTool(s, &mcp.Tool{Name: "list_peers",
		Description: "List LANdrop machines currently online on the LAN, with the address and medium (wired or wireless) used to reach each. A cable path, when up, is preferred over Wi-Fi automatically; transfers already running stay on the path they started on. When a connection fails on the current address (e.g. a firewall blocks LANdrop on that network) but another of the peer's addresses answers, LANdrop switches to that one, logs why, and tries the failed address again after 2 minutes."},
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
		Description: "Read the newest lines of a machine's LANdrop log (the text in its window), oldest first. With file, read its log file instead (~/Library/Logs/LANdrop.log on macOS, %LocalAppData%\\LANdrop\\LANdrop.log on Windows): it spans runs, marks each start, and keeps what the window loses when LANdrop dies: the panic or fatal error that ended a run and Fyne/GLFW errors. Use it after a peer vanished or restarted unexpectedly."},
		func(in logIn, p *peer) (logOut, error) {
			n := cmp.Or(max(in.Lines, 0), defaultLogLines)
			if p == nil {
				if in.File {
					lines, err := readLogFile(n)
					return logOut{Lines: lines}, err
				}
				return logOut{Lines: lastLog(n)}, nil
			}
			r, err := okControl(p, "log", logArgs{Lines: n, File: in.File})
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

	addImagesTool(s, &mcp.Tool{Name: "screenshot",
		Description: "Capture a machine's display, or one window, or a rectangle inside either, as PNG images, optionally zoomed, one or a burst (count, interval_ms). A window is captured from its own pixels, so windows covering it do not show, and DirectX/borderless games work (not exclusive fullscreen); from_screen copies its frame from the screen instead. Image pixels are screen pixels (macOS points) at zoom 1, the units of the windows tool and of window-relative send_input. On macOS the machine needs the Screen Recording permission (window capture: macOS 14+)."},
		func(in screenshotIn, p *peer) ([][]byte, error) {
			r, err := okControl(p, "screenshot", in.screenshotArgs)
			return r.Imgs, err
		})

	addImagesTool(s, &mcp.Tool{Name: "send_input",
		Description: "Control a machine's mouse and keyboard: a mouse action at a position (move, click, double-click, button down/up for drags, scroll), then text and/or a key/chord. Positions are fractions 0..1 of a display, or with window, pixels inside that window (as in its screenshot at zoom 1), on any display. Keys go as virtual keys or, with key_mode scan, as hardware scan codes, which games need; key_action down/up and hold_ms hold keys, key_gap_ms spaces key events out. steps runs a whole script on the machine itself, so the timing does not depend on the network: any step can be a key, text, a mouse action or a pause, and a step with capture takes a screenshot, so one call can click, wait and look; the screenshots come back in order. Input goes to the focused window (focus it first with focus_window: games take input only when focused); background posts it to window instead, without focusing it (Windows; many games ignore it). Input into a window of an elevated process fails unless LANdrop is elevated too (see the window's elevated). On macOS the machine needs the Accessibility permission."},
		func(in inputIn, p *peer) ([][]byte, error) {
			r, err := okControl(p, "input", in.inputScript)
			return r.Imgs, err
		})

	addPeersTool(s, &mcp.Tool{Name: "focus_window",
		Description: "Restore, raise and focus a window, by id, pid, app or title (looked up now). Returns focused, the method that worked, and refused with the reason when the OS would not hand over focus (Windows blocks focus stealing); with minimize_others it then minimizes every other app's windows and tries again. Games take input only while focused."},
		func(in focusIn, p *peer) (focusResult, error) {
			r, err := okControl(p, "focus_window", in.focusArgs)
			if r.Focus == nil {
				return focusResult{}, err
			}
			return *r.Focus, err
		})

	addPeersTool(s, &mcp.Tool{Name: "windows",
		Description: "List a machine's top-level windows, front to back, optionally only those matching window {id, pid, app, title}: id, title, app, pid, frame x/y/w/h in screen pixels (macOS points), state, whether it has focus, scale (DPI scale, 1 = 96 dpi on Windows, 2 = Retina) and elevated (Windows: the process runs as administrator; input into it needs LANdrop elevated too). state is visible, minimized or maximized on Windows; visible or offscreen on macOS (offscreen = minimized, hidden or on another Space). On macOS titles need the Screen Recording permission. To check that a window is present, filter and test for an empty list; to wait for one, use wait_window."},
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
		Description: "Block until a screen area (display, window or a rectangle in either) changes, turns mostly a colour, or shows or loses a text, then return; this is how to be alerted, e.g. until=color color=#00ff00 share=0.6 waits for a rectangle to go mostly green, until=text text=\"Loading\" until a label appears (OCR as in read_text; text_gone until it disappears). The machine captures the area every interval_ms and compares locally, so nothing crosses the network until it returns. Returns met (false = timed out), after_ms, the last measured share, the area's colours (as area_color) and, for text waits, its text. The kill switch on the machine ends the wait."},
		func(in waitIn, p *peer) (waitResult, error) {
			r, err := okControl(p, "wait_area", in.waitArgs)
			if r.Wait == nil {
				return waitResult{}, err
			}
			return *r.Wait, err
		})

	addPeersTool(s, &mcp.Tool{Name: "read_text",
		Description: "Read the text in a screen area (display, window or a rectangle in either) by OCR: Windows.Media.Ocr in the user's languages on Windows, Vision on macOS. Returns text (lines joined by newlines) and lines, each with its words, every one with x, y, w, h in screen pixels (macOS points) relative to the window or display, so a word can be clicked with send_input at window-relative x+w/2, y+h/2. zoom (default 2) enlarges small UI text before recognising."},
		func(in readTextIn, p *peer) (textResult, error) {
			r, err := okControl(p, "read_text", in.readTextArgs)
			if r.Text == nil {
				return textResult{}, err
			}
			return *r.Text, err
		})

	addPeersTool(s, &mcp.Tool{Name: "wait_window",
		Description: "Block until a window {id, pid, app, title} appears (is shown), is gone (closed, minimized or its process ended) or has focus, then return met (false = timed out), after_ms and the matching window. The machine checks every interval_ms locally. The kill switch on the machine ends the wait."},
		func(in waitWindowIn, p *peer) (windowWait, error) {
			r, err := okControl(p, "wait_window", in.waitWindowArgs)
			if r.WinWait == nil {
				return windowWait{}, err
			}
			return *r.WinWait, err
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
