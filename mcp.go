// MCP gateway: the running app serves an MCP server on 127.0.0.1 so a local LLM
// agent can drive peers on the LAN. It binds to localhost only; it is never
// reachable from the network. Each tool forwards to a peer as a control request.
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpAddr = "127.0.0.1:7788"

type peerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"`
}

type diskOut struct {
	Free uint64 `json:"free_bytes"`
}

type execIn struct {
	Peer    string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Line    string `json:"line" jsonschema:"command line, run through the platform shell (sh on macOS, cmd on Windows)"`
	Dir     string `json:"dir,omitempty" jsonschema:"working directory"`
	Timeout int    `json:"timeout,omitempty" jsonschema:"timeout in seconds (default 60)"`
}

type launchIn struct {
	Peer string   `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	App  string   `json:"app" jsonschema:"application to open (name or path)"`
	Args []string `json:"args,omitempty" jsonschema:"arguments passed to the application"`
}

type screenshotIn struct {
	Peer    string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Display int    `json:"display,omitempty" jsonschema:"display index, 0 = primary"`
}

type inputIn struct {
	Peer string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Text string `json:"text,omitempty" jsonschema:"literal text to type"`
	Key  string `json:"key,omitempty" jsonschema:"one key or chord, e.g. enter, tab, cmd+c, ctrl+shift+t"`
}

type updateIn struct {
	Peer  string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Local string `json:"local" jsonschema:"path on this (gateway) machine of the new LANdrop binary for the peer's OS"`
}

type putIn struct {
	Peer   string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Local  string `json:"local" jsonschema:"source file path on this (gateway) machine"`
	Remote string `json:"remote" jsonschema:"destination file path on the peer (~ allowed)"`
}

type getIn struct {
	Peer   string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Remote string `json:"remote" jsonschema:"source file path on the peer (~ allowed)"`
	Local  string `json:"local" jsonschema:"destination file path on this (gateway) machine"`
}

type statusIn struct {
	Peer string `json:"peer,omitempty" jsonschema:"peer id or display name, from list_peers; empty = this (gateway) machine"`
}

type logIn struct {
	Peer  string `json:"peer,omitempty" jsonschema:"peer id or display name, from list_peers; empty = this (gateway) machine"`
	Lines int    `json:"lines,omitempty" jsonschema:"newest n lines (default 50, 0 = default)"`
}

type logOut struct {
	Lines []string `json:"lines"`
}

type hotspotIn struct {
	On   bool   `json:"on" jsonschema:"true = move the LAN to hotspot mode, false = back to router mode"`
	Host string `json:"host,omitempty" jsonschema:"peer id or display name of the machine that should host; empty = this (gateway) machine if it can, else the first peer that can"`
}

type sendIn struct {
	Peer  string `json:"peer" jsonschema:"peer id or display name, from list_peers"`
	Local string `json:"local" jsonschema:"file path on this (gateway) machine"`
}

type listOut struct {
	Peers []peerInfo `json:"peers"`
}

// startMCP runs the MCP HTTP server (localhost only).
// mcpBindTries is how many seconds startMCP waits for the port to free up.
const mcpBindTries = 30

func startMCP() {
	s := mcp.NewServer(&mcp.Implementation{Name: "landrop", Version: "0.1.0"}, nil)

	mcp.AddTool(s, &mcp.Tool{Name: "list_peers",
		Description: "List LANdrop machines currently online on the LAN."},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listOut, error) {
			out := listOut{Peers: []peerInfo{}}
			for _, p := range sortedPeers() {
				out.Peers = append(out.Peers, peerInfo{ID: p.ID, Name: p.Name, Addr: p.Addr})
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "status",
		Description: "Report what a machine is doing right now: running file transfers with progress, running exec jobs, the Wi-Fi mode (router, hotspot-host, hotspot-client), and whether remote control is on. Without a peer it reports this machine."},
		func(_ context.Context, _ *mcp.CallToolRequest, in statusIn) (*mcp.CallToolResult, status, error) {
			if in.Peer == "" {
				return nil, snapshot(), nil
			}
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, status{}, err
			}
			r, err := callControl(p, "status", struct{}{})
			if err != nil {
				return nil, status{}, err
			}
			if !r.OK {
				return nil, status{}, fmt.Errorf("%s", r.Err)
			}
			return nil, *r.Stat, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "disk_free",
		Description: "Report the free disk space where a machine's received files land (its Downloads folder). Without a peer it reports this machine."},
		func(_ context.Context, _ *mcp.CallToolRequest, in statusIn) (*mcp.CallToolResult, diskOut, error) {
			if in.Peer == "" {
				free, err := freeBytes(downloadsDir())
				return nil, diskOut{Free: free}, err
			}
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, diskOut{}, err
			}
			free, err := peerFree(p)
			return nil, diskOut{Free: free}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "log",
		Description: "Read the newest lines of a machine's LANdrop log (the text in its window), oldest first. Without a peer it reads this machine's log."},
		func(_ context.Context, _ *mcp.CallToolRequest, in logIn) (*mcp.CallToolResult, logOut, error) {
			if in.Lines <= 0 {
				in.Lines = 50
			}
			if in.Peer == "" {
				return nil, logOut{Lines: lastLog(in.Lines)}, nil
			}
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, logOut{}, err
			}
			r, err := callControl(p, "log", logArgs{Lines: in.Lines})
			if err != nil {
				return nil, logOut{}, err
			}
			if !r.OK {
				return nil, logOut{}, fmt.Errorf("%s", r.Err)
			}
			if r.Log == nil {
				r.Log = []string{}
			}
			return nil, logOut{Lines: r.Log}, nil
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

	mcp.AddTool(s, &mcp.Tool{Name: "send_file",
		Description: "Send a file to a peer's Downloads folder, like dropping it on the window: resumable, and it survives a Wi-Fi mode switch. Returns at once; poll status for progress."},
		func(_ context.Context, _ *mcp.CallToolRequest, in sendIn) (*mcp.CallToolResult, status, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, status{}, err
			}
			if st, err := os.Stat(in.Local); err != nil || !st.Mode().IsRegular() {
				return nil, status{}, fmt.Errorf("not a regular file: %s", in.Local)
			}
			go sendPath(p, in.Local, filepath.Base(in.Local), time.Now().Format(xferLayout))
			return nil, snapshot(), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "exec",
		Description: "Run a shell command on a peer and return its combined output and exit code. The peer must have remote control enabled and the matching passphrase."},
		func(_ context.Context, _ *mcp.CallToolRequest, in execIn) (*mcp.CallToolResult, ctrlResp, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, ctrlResp{}, err
			}
			r, err := callControl(p, "exec", execArgs{Line: in.Line, Dir: in.Dir, Timeout: in.Timeout})
			return nil, r, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "launch_app",
		Description: "Open a desktop application on a peer."},
		func(_ context.Context, _ *mcp.CallToolRequest, in launchIn) (*mcp.CallToolResult, ctrlResp, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, ctrlResp{}, err
			}
			r, err := callControl(p, "launch", launchArgs{App: in.App, Args: in.Args})
			return nil, r, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "screenshot",
		Description: "Capture a peer's screen and return it as a PNG image. On macOS the peer needs the Screen Recording permission."},
		func(_ context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, struct{}, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, struct{}{}, err
			}
			r, err := callControl(p, "screenshot", screenshotArgs{Display: in.Display})
			if err != nil {
				return nil, struct{}{}, err
			}
			if !r.OK {
				return nil, struct{}{}, fmt.Errorf("%s", r.Err)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: r.Img, MIMEType: "image/png"}}}, struct{}{}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "send_input",
		Description: "Type text or press a key/chord on a peer. On macOS the peer needs the Accessibility permission."},
		func(_ context.Context, _ *mcp.CallToolRequest, in inputIn) (*mcp.CallToolResult, ctrlResp, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, ctrlResp{}, err
			}
			r, err := callControl(p, "input", inputArgs{Text: in.Text, Key: in.Key})
			return nil, r, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "put_file",
		Description: "Copy a file from this machine to a peer at an explicit destination path."},
		func(_ context.Context, _ *mcp.CallToolRequest, in putIn) (*mcp.CallToolResult, ctrlResp, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, ctrlResp{}, err
			}
			r, err := putFile(p, "put", in.Local, in.Remote)
			return nil, r, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "update_peer",
		Description: "Replace a peer's LANdrop with the given binary and restart it in place (landrop.exe for a Windows peer, the landrop executable from LANdrop.app/Contents/MacOS for a Mac). The peer reappears in list_peers with a new id after a few seconds. Needs remote control and the passphrase on the peer."},
		func(_ context.Context, _ *mcp.CallToolRequest, in updateIn) (*mcp.CallToolResult, ctrlResp, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, ctrlResp{}, err
			}
			r, err := putFile(p, "update", in.Local, "")
			return nil, r, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_file",
		Description: "Copy a file from a peer to an explicit destination path on this machine."},
		func(_ context.Context, _ *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, ctrlResp, error) {
			p, err := findPeer(in.Peer)
			if err != nil {
				return nil, ctrlResp{}, err
			}
			r, err := getFile(p, in.Remote, in.Local)
			return nil, r, err
		})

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
