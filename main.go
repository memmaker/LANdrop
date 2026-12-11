// LANdrop: LAN peer discovery, chat and file transfer. Single binary, no server.
package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// rsrc_windows_amd64.syso carries Icon.png as the Windows exe icon, so every go build embeds it.
// Regenerate after changing Icon.png (macOS, mingw-w64):
//go:generate sh -c "sips -z 256 256 Icon.png --out /tmp/landrop256.png && sips -s format ico /tmp/landrop256.png --out /tmp/landrop.ico && echo '1 ICON \"/tmp/landrop.ico\"' | x86_64-w64-mingw32-windres -O coff -o rsrc_windows_amd64.syso"

//go:embed Icon.png
var iconPNG []byte

const (
	mcastAddr  = "239.77.77.77:7777"
	mcastAddr6 = "[ff02::4c44]:7777" // link-local scope
)

type beacon struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`
	Host bool   `json:"host,omitempty"` // can host a hotspot
	// Hosting: is hosting a hotspot right now.
	Hosting bool `json:"hosting,omitempty"`
}

// How often the free disk space in the window title is refreshed.
const titleRefresh = 5 * time.Second

// showTitle puts this machine's name and its free disk space in the title bar.
func showTitle(w fyne.Window) {
	title := "LANdrop - " + myName()
	if free, err := freeBytes(downloadsDir()); err != nil {
		title += " · free space: " + err.Error()
	} else {
		title += " · " + humanBytes(float64(free)) + " free"
	}
	w.SetTitle(title)
}

// downloadsDir is where received files land.
func downloadsDir() string {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, "Downloads")
	os.MkdirAll(dir, 0o755)
	return dir
}

type header struct {
	Type string `json:"type"` // "chat" | "file" | "control" | "hotspot" | "disk"
	// Stream: the sender of a file speaks the streaming delta copy (delta.go).
	// A receiver without it answers with a plain resume offset instead.
	Stream bool   `json:"stream,omitempty"`
	From   string `json:"from"`
	Text   string `json:"text,omitempty"`
	Name   string `json:"name,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Xfer   string `json:"xfer,omitempty"` // transfer timestamp; groups files of one drop

	// request fields (Type == "control" or "hotspot")
	Op   string          `json:"op,omitempty"`   // e.g. "exec", "launch"; hotspot: see hotspot.go
	Pass string          `json:"pass,omitempty"` // shared passphrase, compared on the receiver; also on files, for self-update
	Data json.RawMessage `json:"data,omitempty"` // op-specific payload
}

// appID must match ID in FyneApp.toml.
const appID = "com.memmaker.landrop"

const xferLayout = "2006-01-02_15-04-05"

type peer struct {
	beacon
	Addr  string          // best path: IPv4, or IPv6 link-local with its zone ("fe80::1%en0")
	Link  link            // medium of Addr
	Seen  time.Time       // last beacon
	paths map[string]path // every address the peer was heard at recently; copied, never shared
}

// link is the medium a path runs over.
type link int

const (
	linkWireless link = iota
	linkWired
)

func (l link) String() string {
	if l == linkWired {
		return "wired"
	}
	return "wireless"
}

// path is one address a peer is heard at.
type path struct {
	seen time.Time
	link link
	v4   bool
}

// rank orders paths: a cable beats Wi-Fi, then IPv4 beats IPv6 link-local.
func (p path) rank() int {
	r := 0
	if p.link == linkWired {
		r += 2
	}
	if p.v4 {
		r++
	}
	return r
}

var (
	self      beacon
	mu        sync.Mutex
	peers     = map[string]*peer{}
	logBox    = container.NewVBox() // runs of plain lines in one selectable label, file lines as link rows
	logTail   *widget.Label         // label taking plain lines; nil after a file row
	logScroll = container.NewVScroll(logBox)
	peerList  *widget.List
	selected  = -1
	transfers = container.NewVBox()
	subfolder bool // receive each transfer into Downloads/<timestamp>/
	gui       bool

	// remote control: an agent on this machine drives peers over the MCP server
	// (localhost only). A peer runs a request only if its own toggle is on and
	// the shared passphrase matches. Off by default.
	remoteOn bool
	remotePw string
)

func remoteAllowed() bool { mu.Lock(); defer mu.Unlock(); return remoteOn }
func remotePass() string  { mu.Lock(); defer mu.Unlock(); return remotePw }

// ctrlStatus shows which remote op is running right now (the "being controlled"
// indicator). setControlled("") clears it.
var ctrlStatus = widget.NewLabel("")

// Sample texts that size the fixed-width parts of the window. Nothing in the
// window takes its size from text that changes while it runs: such text gets a
// fixed slot and is cut off with an ellipsis when it does not fit.
const (
	sampleTransferName = "From A-Peer-Name  a-file-name.ext"
	// samplePeerName sizes the peer list's minimum width, so the rest of the
	// window can never squeeze it unreadable.
	samplePeerName = "A-Peer-Name-Here"
	// sampleTransferStat sizes the progress bar, which shows this text inside.
	sampleTransferStat = "999.9 MB of 999.9 MB  99.9 MB/s  ETA 9h59m"
)

// fixedLabel puts l in a slot as wide as sample, whatever text l shows later.
// sampleMin lays its objects over each other with a fixed minimum size, so
// changing text inside them never resizes the window.
type sampleMin struct{ size fyne.Size }

func (m sampleMin) MinSize([]fyne.CanvasObject) fyne.Size { return m.size }

func (m sampleMin) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(size)
	}
}

func fixedLabel(l *widget.Label, sample string) fyne.CanvasObject {
	l.Truncation = fyne.TextTruncateEllipsis
	return container.NewGridWrap(widget.NewLabel(sample).MinSize(), l)
}

// fixedWidth gives o the size of a label showing sample.
func fixedWidth(o fyne.CanvasObject, sample string) fyne.CanvasObject {
	return container.NewGridWrap(widget.NewLabel(sample).MinSize(), o)
}

func setControlled(s string) {
	if !gui {
		return
	}
	fyne.Do(func() {
		if s == "" {
			ctrlStatus.SetText("")
		} else {
			ctrlStatus.SetText("● remote active — " + s)
		}
	})
}

// listenBoth opens the TCP listener and a UDP socket on the same port, so the
// one port in our beacon reaches both: TCP for requests, UDP for the beacons
// peers send us directly.
func listenBoth() (net.Listener, *net.UDPConn) {
	var err error
	for try := 0; try < 20; try++ {
		var ln net.Listener
		if ln, err = net.Listen("tcp", ":0"); err != nil {
			break
		}
		var udp *net.UDPConn
		if udp, err = net.ListenUDP("udp", &net.UDPAddr{Port: ln.Addr().(*net.TCPAddr).Port}); err == nil {
			return ln, udp
		}
		ln.Close() // that port is taken for UDP; try another
	}
	panic(err)
}

func main() {
	logErr := openLogFile() // first, so a failed start is in it too
	host, _ := os.Hostname()
	self = beacon{ID: fmt.Sprintf("%s-%d", host, os.Getpid()), Name: host, Host: platform.canHost}

	ln, beacons := listenBoth()
	self.Port = ln.Addr().(*net.TCPAddr).Port

	// The ID is fixed in code, not only in FyneApp.toml metadata (which only
	// `fyne package` embeds): preferences (name, passphrase, remote toggle) live
	// under it, so a plain `go build` or a self-update must keep finding them.
	a := app.NewWithID(appID)
	a.SetIcon(fyne.NewStaticResource("Icon.png", iconPNG))
	gui = true
	if logErr != nil {
		appendLog("log file: " + logErr.Error())
	}
	if n := a.Preferences().String("name"); n != "" {
		self.Name = n
	}
	w := a.NewWindow("LANdrop - " + self.Name)
	go func() {
		for ; ; time.Sleep(titleRefresh) {
			fyne.Do(func() { showTitle(w) })
		}
	}()

	peerList = widget.NewList(
		func() int { mu.Lock(); defer mu.Unlock(); return len(peers) },
		func() fyne.CanvasObject { return newPeerRow() },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if p := sortedPeers(); i < len(p) {
				r := o.(*peerRow)
				r.id = p[i].ID
				r.SetText(p[i].Name + "  · " + p[i].Link.String())
			}
		})
	peerList.OnSelected = func(i widget.ListItemID) { selected = i }
	peerList.OnUnselected = func(widget.ListItemID) { selected = -1 }

	msg := widget.NewEntry()
	msg.SetPlaceHolder("Message (Enter to send) · /name <new name>")
	msg.OnSubmitted = func(s string) {
		if s == "" {
			return
		}
		if n, ok := strings.CutPrefix(s, "/name "); ok {
			n = strings.TrimSpace(n)
			if n == "" || len(n) > 64 {
				appendLog("usage: /name <new name>")
				return
			}
			mu.Lock()
			self.Name = n
			mu.Unlock()
			a.Preferences().SetString("name", n)
			showTitle(w)
			appendLog("you are now \"" + n + "\" (peers update within a few seconds)")
			msg.SetText("")
			return
		}
		if p := target(w); p != nil {
			go send(p, header{Type: "chat", From: myName(), Text: s}, nil)
			appendLog("me -> " + p.Name + ": " + s)
			msg.SetText("")
		}
	}
	sendFile := widget.NewButton("Send File…", func() {
		p := target(w)
		if p == nil {
			return
		}
		dialog.ShowFileOpen(func(r fyne.URIReadCloser, err error) {
			if err != nil || r == nil {
				return
			}
			path := r.URI().Path()
			r.Close()
			go sendPath(p, path, filepath.Base(path), time.Now().Format(xferLayout))
		}, w)
	})
	screenBtn := widget.NewButton("Screen…", func() {
		if p := target(w); p != nil {
			go openScreen(p)
		}
	})
	// Hotspot: one toggle for the whole LAN, see hotspot.go.
	hotspotLabel := map[wifiMode]string{wifiRouter: "Hotspot", wifiHost: "Stop Hotspot", wifiClient: "Stop Hotspot"}
	var hotspot *widget.Button
	hotspot = widget.NewButton(hotspotLabel[wifiRouter], func() {
		var host *peer // the selected peer hosts, if it can; else this machine
		if p := sortedPeers(); selected >= 0 && selected < len(p) && p[selected].Host {
			host = p[selected]
		}
		hotspot.Disable()
		go func() {
			if err := toggleHotspot(host); err != nil {
				appendLog("hotspot error: " + err.Error())
			}
			fyne.Do(hotspot.Enable)
		}()
	})
	onWifiMode = func(m wifiMode) { fyne.Do(func() { hotspot.SetText(hotspotLabel[m]) }) }
	var hotspotSize fyne.Size // room for the widest label, so the button never changes size
	for _, text := range hotspotLabel {
		hotspotSize = hotspotSize.Max(widget.NewButton(text, nil).MinSize())
	}
	hotspotSlot := container.NewGridWrap(hotspotSize, hotspot)
	subfolder = a.Preferences().Bool("subfolder")
	sub := widget.NewCheck("Subfolder per Transfer", func(b bool) { subfolder = b; a.Preferences().SetBool("subfolder", b) })
	sub.SetChecked(subfolder)

	// Remote control: opt-in toggle + shared passphrase. Both persist in prefs.
	mu.Lock()
	remotePw = a.Preferences().String("remotepw")
	remoteOn = a.Preferences().Bool("remoteon")
	mu.Unlock()
	pw := widget.NewEntry()
	pw.SetPlaceHolder("shared passphrase")
	pw.SetText(remotePw)
	pw.OnChanged = func(s string) { mu.Lock(); remotePw = s; mu.Unlock(); a.Preferences().SetString("remotepw", s) }
	// Banner shown only while remote control is on, with a kill switch that
	// stops in-flight commands and turns remote control off.
	var remote *widget.Check
	ctrlStatus.Truncation = fyne.TextTruncateEllipsis
	warn := widget.NewLabel("⚠ Remote control is ON — agents with the passphrase can control this machine")
	warn.Truncation = fyne.TextTruncateEllipsis
	kill := widget.NewButton("Kill switch", func() {
		n := killAll()
		mu.Lock()
		remoteOn = false
		mu.Unlock()
		a.Preferences().SetBool("remoteon", false)
		remote.SetChecked(false)
		appendLog(fmt.Sprintf("KILL SWITCH: remote control off, cancelled %d running command(s)", n))
	})
	kill.Importance = widget.DangerImportance
	// The running op gets its own line: beside the warning it had no room left.
	banner := container.NewVBox(container.NewBorder(nil, nil, nil, kill, warn), ctrlStatus)
	setBanner := func(on bool) {
		if on {
			banner.Show()
		} else {
			banner.Hide()
		}
	}

	remote = widget.NewCheck("Allow Remote Control", func(b bool) {
		mu.Lock()
		remoteOn = b
		mu.Unlock()
		a.Preferences().SetBool("remoteon", b)
		setBanner(b)
		if b {
			appendLog("remote control ENABLED: paired agents can run commands here")
		}
	})
	remote.SetChecked(remoteOn)
	setBanner(remoteOn)
	go startMCP() // serves the agent on 127.0.0.1 only
	go removeOldBinary()

	ctrlBar := container.NewVBox(container.NewBorder(nil, nil, remote, nil, pw), banner)
	split := container.NewHSplit(container.New(sampleMin{widget.NewLabel(samplePeerName).MinSize()}, peerList),
		container.NewBorder(ctrlBar, container.NewBorder(nil, nil, nil, container.NewHBox(sub, hotspotSlot, screenBtn, sendFile), msg), nil, nil, container.NewBorder(nil, transfers, nil, nil, logScroll)))
	split.Offset = 0.3
	w.SetContent(withTooltips(split))
	w.SetOnDropped(func(_ fyne.Position, uris []fyne.URI) {
		p := target(w)
		if p == nil {
			return
		}
		xfer := time.Now().Format(xferLayout)
		for _, u := range uris {
			root := u.Path()
			if st, err := os.Stat(root); err == nil && st.IsDir() {
				dropFolder(p, root)
				continue
			}
			go sendPath(p, root, filepath.Base(root), xfer)
		}
	})
	w.Resize(fyne.NewSize(800, 500))

	go announce()
	go discover()
	go readBeacons(beacons)
	go watchStalls()
	go restoreMode()
	// A host that left the router for its hotspot must not stay that way with
	// the window gone.
	a.Lifecycle().SetOnStopped(func() {
		if platform.leavesRouter && currentMode() == wifiHost {
			if err := platform.stop(); err != nil {
				fmt.Fprintln(os.Stderr, "stop hotspot:", err)
			}
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	// Starts hidden in the system tray (menu bar on macOS); closing the window
	// hides it again, the tray's Quit ends LANdrop.
	if d, ok := a.(desktop.App); ok {
		d.SetSystemTrayMenu(fyne.NewMenu("LANdrop", fyne.NewMenuItem("Show LANdrop", w.Show)))
		d.SetSystemTrayIcon(fyne.NewStaticResource("Icon.png", iconPNG))
		w.SetCloseIntercept(w.Hide)
		a.Run()
		return
	}
	w.ShowAndRun()
}

// dropFolder mirrors a folder dropped on the window into the peer's
// Downloads/<folder>: an exact copy, so files the source lacks are removed
// there. Removing needs the peer's trust, so it goes over push: the peer must
// have remote control on and this machine's passphrase, else the job fails
// with the reason in the log. The peer's "Subfolder per Transfer" does not
// apply to it.
func dropFolder(p *peer, root string) {
	remote := "~/Downloads/" + filepath.Base(root)
	startSync(p, sending, root, remote, func() (ctrlResp, error) {
		return push(p, root, remote, syncOpts{Mode: syncMirror, Conns: defaultConns})
	})
}

var sem = make(chan struct{}, 4) // ponytail: max 4 parallel sends, raise if LAN is idle on many small files

func sendPath(p *peer, path, name, xfer string) {
	sem <- struct{}{}
	defer func() { <-sem }()
	f, err := os.Open(path)
	if err != nil {
		appendLog("error: " + err.Error())
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	appendLog(fmt.Sprintf("sending %s (%s) -> %s", name, humanBytes(float64(st.Size())), p.Name))
	t := time.Now()
	if err := sendFileRetry(p, header{Type: "file", From: myName(), Name: name, Size: st.Size(), Xfer: xfer, Pass: remotePass()}, f); err != nil {
		appendLog("error: " + err.Error())
		return
	}
	appendLog(fmt.Sprintf("sent %s in %s (%s/s)", name, time.Since(t).Round(time.Millisecond), humanBytes(float64(st.Size())/time.Since(t).Seconds())))
}

func myName() string { mu.Lock(); defer mu.Unlock(); return self.Name }

func sortedPeers() []*peer {
	mu.Lock()
	defer mu.Unlock()
	out := make([]*peer, 0, len(peers))
	for _, p := range peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func target(w fyne.Window) *peer {
	if p := sortedPeers(); selected >= 0 && selected < len(p) {
		return p[selected]
	}
	dialog.ShowInformation("No peer", "Select a computer on the left first.", w)
	return nil
}

// logKeep is how many log lines are kept for the MCP log tool.
const logKeep = 1000

var (
	logMu    sync.Mutex
	logLines []string
)

// keepLine keeps a log line for the MCP log tool and in the log file.
func keepLine(line string) {
	logMu.Lock()
	defer logMu.Unlock()
	logLines = append(logLines, line)
	if len(logLines) > logKeep {
		logLines = logLines[len(logLines)-logKeep:]
	}
	writeLogFile(line)
}

func appendLog(s string) {
	line := time.Now().Format("15:04:05 ") + s
	keepLine(line)
	if !gui {
		return // no GUI (tests)
	}
	fyne.Do(func() {
		if logTail == nil {
			logTail = widget.NewLabel(line)
			logTail.Wrapping = fyne.TextWrapWord
			logTail.Selectable = true
			logBox.Add(logTail)
		} else {
			logTail.SetText(logTail.Text + "\n" + line)
		}
		logScroll.ScrollToBottom()
	})
}

// appendFileLog logs prefix+path+suffix with path as a link to a Show/Open menu.
func appendFileLog(prefix, path, suffix string) {
	line := time.Now().Format("15:04:05 ") + prefix
	keepLine(line + path + suffix)
	if !gui {
		return
	}
	fyne.Do(func() {
		// The link shows only the leaf (full path on hover) and the rest is cut
		// to the window, so a long path never widens the window.
		rest := widget.NewLabel(suffix)
		rest.Truncation = fyne.TextTruncateEllipsis
		logBox.Add(container.NewBorder(nil, nil, container.NewHBox(widget.NewLabel(line), newFileLink(path, leaf(path))), nil, rest))
		logTail = nil
		logScroll.ScrollToBottom()
	})
}

// fileLink is a file or folder shown as text (usually its leaf); hovering
// shows the full path, a click offers Show and Open.
type fileLink struct {
	widget.Hyperlink
	path string
}

func (l *fileLink) MouseIn(e *desktop.MouseEvent) {
	l.Hyperlink.MouseIn(e)
	showTip(l.path, e.AbsolutePosition)
}

func (l *fileLink) MouseMoved(e *desktop.MouseEvent) {
	l.Hyperlink.MouseMoved(e)
	moveTip(e.AbsolutePosition)
}

func (l *fileLink) MouseOut() {
	l.Hyperlink.MouseOut()
	hideTip()
}

// showPath reveals path in Finder/Explorer. If it is gone (moved, deleted),
// it shows the nearest folder above it that still exists, and says so.
func showPath(path string) error {
	p := filepath.Clean(path) // native separators: Explorer needs backslashes
	if _, err := os.Stat(p); err == nil {
		return revealFile(p)
	}
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil {
			appendLog(p + " no longer exists, showing " + dir)
			return openFile(dir)
		}
		if dir == filepath.Dir(dir) {
			return fmt.Errorf("no longer exists")
		}
	}
}

// leaf is the last element of a path in either OS's notation.
func leaf(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func newFileLink(path, text string) *fileLink {
	l := &fileLink{path: path}
	l.Text = text
	l.ExtendBaseWidget(l)
	return l
}

func (l *fileLink) Tapped(e *fyne.PointEvent) {
	hideTip()
	run := func(what string, f func() error) {
		if err := f(); err != nil {
			appendLog(what + " " + l.path + ": " + err.Error())
		}
	}
	menu := fyne.NewMenu("",
		fyne.NewMenuItem("Show", func() { run("show", func() error { return showPath(l.path) }) }),
		fyne.NewMenuItem("Open", func() {
			run("open", func() error {
				p := filepath.Clean(l.path)
				if _, err := os.Stat(p); err != nil {
					return fmt.Errorf("no longer exists")
				}
				return openFile(p)
			})
		}))
	widget.ShowPopUpMenuAtPosition(menu, fyne.CurrentApp().Driver().CanvasForObject(l), e.AbsolutePosition)
}

// lastLog returns the newest n log lines, oldest first; n <= 0 means all kept.
func lastLog(n int) []string {
	logMu.Lock()
	defer logMu.Unlock()
	if n <= 0 || n > len(logLines) {
		n = len(logLines)
	}
	return append([]string{}, logLines[len(logLines)-n:]...)
}

// lanIface is one network a machine is on: an interface and its address there.
// A machine can be on several at once (a hotspot host is on the router's
// network and its own), and they come and go, so discovery follows them.
// IPv4 is the normal case; v6 entries are IPv6 link-local, for links that hand
// out no IPv4 address.
type lanIface struct {
	ifi  net.Interface
	ip   string
	nets []*net.IPNet // every IPv4 subnet on the interface (it may have several); nil for v6
	v6   bool
	link link
}

func lanIfaces() []lanIface {
	var out []lanIface
	ifs, err := net.Interfaces()
	if err != nil {
		appendLog("network error: " + err.Error())
		return nil
	}
	var wired map[string]bool
	if platform.wired != nil {
		wired = platform.wired()
	}
	const want, skip = net.FlagUp | net.FlagRunning | net.FlagMulticast, net.FlagLoopback | net.FlagPointToPoint
	for _, ifi := range ifs {
		if ifi.Flags&want != want || ifi.Flags&skip != 0 {
			continue
		}
		var ip4, ip6 string
		var nets4 []*net.IPNet
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			// IPv4 link-local (169.254/16) only on a cable: a direct cable has
			// no DHCP, and Windows may have IPv6 off on it.
			if n.IP.To4() != nil && (!n.IP.IsLinkLocalUnicast() || wired[ifi.Name]) {
				nets4 = append(nets4, n)
			}
			switch linkLocal := n.IP.IsLinkLocalUnicast(); {
			case n.IP.To4() != nil && (!linkLocal || wired[ifi.Name]) && ip4 == "":
				ip4 = n.IP.String()
			case n.IP.To4() == nil && linkLocal && ip6 == "":
				ip6 = n.IP.String()
			}
		}
		l := linkWireless
		if wired[ifi.Name] {
			l = linkWired
		}
		if ip4 != "" {
			out = append(out, lanIface{ifi, ip4, nets4, false, l})
		}
		if ip6 != "" && (l == linkWired || platform.linkLocal != nil && platform.linkLocal(ifi.Name)) {
			out = append(out, lanIface{ifi, ip6, nil, true, l})
		}
	}
	return out
}

// errLog logs an error per key only when it changes, for loops that would
// otherwise repeat it every few seconds.
type errLog map[string]string

func (l errLog) note(key string, err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if l[key] != msg {
		l[key] = msg
		if err != nil {
			appendLog(key + ": " + msg)
		} else {
			appendLog(key + ": ok now")
		}
	}
}

func (l lanIface) family() string {
	if l.v6 {
		return "IPv6"
	}
	return "IPv4"
}

// announce sends our beacon every 2s: multicast on every network we are on, so
// new peers find us, and directly to every peer we already know. The direct
// copy keeps peers together when a router stops forwarding multicast for a
// while, which Wi-Fi routers do after a machine re-joins.
func announce() {
	group4, _ := net.ResolveUDPAddr("udp4", mcastAddr)
	group6, _ := net.ResolveUDPAddr("udp6", mcastAddr6)
	c4, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		appendLog("multicast error: " + err.Error())
		return
	}
	c6, err := net.ListenPacket("udp6", ":0")
	if err != nil {
		appendLog("multicast error: " + err.Error())
		return
	}
	pc4, pc6 := ipv4.NewPacketConn(c4), ipv6.NewPacketConn(c6)
	errs := errLog{}
	for ; ; time.Sleep(2 * time.Second) {
		mu.Lock()
		b, _ := json.Marshal(self)
		mu.Unlock()
		for _, l := range lanIfaces() {
			var err error
			if l.v6 {
				if err = pc6.SetMulticastInterface(&l.ifi); err == nil {
					_, err = c6.WriteTo(b, &net.UDPAddr{IP: group6.IP, Port: group6.Port, Zone: l.ifi.Name})
				}
			} else if err = pc4.SetMulticastInterface(&l.ifi); err == nil {
				_, err = c4.WriteTo(b, group4)
			}
			errs.note("announce on "+l.ifi.Name+" ("+l.family()+")", err)
		}
		direct := func(addr string) error {
			to, err := net.ResolveUDPAddr("udp", addr)
			if err != nil {
				return err
			}
			if to.IP.To4() != nil {
				_, err = c4.WriteTo(b, to)
			} else {
				_, err = c6.WriteTo(b, to)
			}
			return err
		}
		for _, p := range sortedPeers() {
			errs.note("beacon to "+p.Name, direct(net.JoinHostPort(p.Addr, fmt.Sprint(p.Port))))
		}
		for _, addr := range formerAddrs() {
			direct(addr) // a guess at where a lost peer may be again; failing is the normal case
		}
	}
}

// Addresses where peers were reachable until recently. A peer that changes
// network (hotspot mode on or off) comes back at one of them, and a beacon sent
// straight there finds it without waiting for the router's multicast.
const formerKeep = 5 * time.Minute

var former = map[string]time.Time{} // "host:port" -> when to forget it; guarded by mu

// rememberAddr must be called with mu held.
func rememberAddr(p *peer) {
	former[net.JoinHostPort(p.Addr, fmt.Sprint(p.Port))] = time.Now().Add(formerKeep)
}

func formerAddrs() []string {
	mu.Lock()
	defer mu.Unlock()
	current := map[string]bool{}
	for _, p := range peers {
		current[net.JoinHostPort(p.Addr, fmt.Sprint(p.Port))] = true
	}
	var out []string
	for addr, until := range former {
		switch {
		case time.Now().After(until):
			delete(former, addr)
		case !current[addr]:
			out = append(out, addr)
		}
	}
	return out
}

// discover listens for beacons on every network we are on; peers unseen for 7s
// are dropped.
func discover() {
	group4, _ := net.ResolveUDPAddr("udp4", mcastAddr)
	group6, _ := net.ResolveUDPAddr("udp6", mcastAddr6)
	type network struct { // a new address on an interface means a new network
		name string
		ip   string
	}
	listening := map[network]*net.UDPConn{}
	errs := errLog{}
	for ; ; time.Sleep(2 * time.Second) {
		now := map[network]bool{}
		for _, l := range lanIfaces() {
			key := network{l.ifi.Name, l.ip}
			now[key] = true
			if listening[key] != nil {
				continue
			}
			var c *net.UDPConn
			var err error
			if l.v6 {
				c, err = net.ListenMulticastUDP("udp6", &l.ifi, group6)
			} else {
				c, err = net.ListenMulticastUDP("udp4", &l.ifi, group4)
			}
			errs.note("listen on "+l.ifi.Name+" ("+l.family()+")", err)
			if err != nil {
				continue
			}
			listening[key] = c
			go readBeacons(c)
		}
		for key, c := range listening {
			if !now[key] {
				c.Close() // ends its readBeacons
				delete(listening, key)
			}
		}
		mu.Lock()
		for id, p := range peers {
			if time.Since(p.Seen) > 7*time.Second {
				rememberAddr(p)
				delete(peers, id)
			}
		}
		mu.Unlock()
		fyne.Do(peerList.Refresh)
	}
}

// readBeacons records peers heard on c until c is closed.
func readBeacons(c *net.UDPConn) {
	c.SetReadBuffer(1 << 16)
	buf := make([]byte, 1500)
	for {
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			return
		}
		var b beacon
		if json.Unmarshal(buf[:n], &b) == nil && b.ID != self.ID {
			heard(b, from)
			followHost(b)
		}
	}
}

// A path heard from this recently is usable; the best usable one is the peer's Addr.
const pathFresh = 5 * time.Second

// linkOf finds the medium a beacon arrived over: the interface whose IPv4
// subnet holds the sender, or the one named by an IPv6 sender's zone. Family
// decides, not the zone: a dual-stack socket on Windows reports an IPv4 sender
// as IPv4-mapped with a zone, on an interface that may have IPv6 off.
// ok is false for a sender on none of our networks: replies to it would leave
// by the default route and never arrive, so it is no path.
func linkOf(from *net.UDPAddr) (l link, ok bool) {
	v4 := from.IP.To4() != nil
	for _, i := range lanIfaces() {
		if !v4 && i.v6 && i.ifi.Name == from.Zone {
			return i.link, true
		}
		for _, n := range i.nets {
			if v4 && n.Contains(from.IP) {
				return i.link, true
			}
		}
	}
	return linkWireless, false
}

var offNet = errLog{} // guarded by mu

// heard records a beacon from a peer and moves it to its best fresh path, so
// a cable plugged in takes over within one beacon and Wi-Fi takes back over
// once the cable's beacons stop. Ties keep the current path.
func heard(b beacon, from *net.UDPAddr) {
	now := time.Now()
	addr := from.IP.String()
	if from.IP.To4() == nil && from.Zone != "" {
		addr += "%" + from.Zone
	}
	l, ok := linkOf(from)
	var err error
	if !ok {
		err = fmt.Errorf("%s is on none of this machine's networks; ignoring that address (two subnets on one adapter?)", addr)
	}
	mu.Lock()
	offNet.note(b.Name+" at "+addr, err)
	mu.Unlock()
	if ok {
		heardAt(b, addr, path{now, l, from.IP.To4() != nil})
	}
}

func heardAt(b beacon, addr string, at path) {
	mu.Lock()
	defer mu.Unlock()
	old := peers[b.ID]
	p := &peer{beacon: b, Seen: at.seen, paths: map[string]path{addr: at}}
	if old != nil {
		for a, q := range old.paths {
			if a != addr && at.seen.Sub(q.seen) < pathFresh {
				p.paths[a] = q
			}
		}
	}
	best := addr
	for a := range p.paths {
		if br := p.rankOf(best); p.rankOf(a) > br || p.rankOf(a) == br && old != nil && a == old.Addr {
			best = a
		}
	}
	p.Addr, p.Link = best, p.paths[best].link
	if old != nil && old.Addr != p.Addr {
		rememberAddr(old)
		appendLog(fmt.Sprintf("%s: now via %s (%s)", b.Name, p.Addr, p.Link))
	}
	peers[b.ID] = p
}

// A path that refused connections while another of the peer's paths took them
// is passed over for this long; then it competes by rank again, so a fixed
// firewall wins the cable back.
const refusedKeep = 2 * time.Minute

type peerAddr struct{ id, addr string }

var refused = map[peerAddr]time.Time{} // when each refused path competes again; guarded by mu

// rankOf is the rank of p's path at a, below every working path while a refuses
// connections. Must be called with mu held.
func (p *peer) rankOf(a string) int {
	const belowWorking = 4 // above every path.rank()
	r := p.paths[a].rank()
	if until, ok := refused[peerAddr{p.ID, a}]; ok {
		if time.Now().Before(until) {
			return r - belowWorking
		}
		delete(refused, peerAddr{p.ID, a})
	}
	return r
}

// dialPeer connects to p over its current path, and when that fails, over its
// other fresh paths, best first. A path that answers instead becomes the peer's
// path and the failed one is passed over for refusedKeep: a peer heard on a
// path whose firewall drops connections stays usable. Every connection to a
// peer goes through here.
func dialPeer(p *peer) (net.Conn, error) {
	mu.Lock()
	addrs := []string{p.Addr}
	var others []string
	for a, q := range p.paths {
		if a != p.Addr && time.Since(q.seen) < pathFresh {
			others = append(others, a)
		}
	}
	sort.Slice(others, func(i, j int) bool { return p.paths[others[i]].rank() > p.paths[others[j]].rank() })
	mu.Unlock()
	addrs = append(addrs, others...)
	var first error
	for _, a := range addrs {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(a, fmt.Sprint(p.Port)), 5*time.Second)
		if err == nil {
			if first != nil {
				useInstead(p.ID, addrs[0], a, first)
			}
			return c, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

// useInstead moves peer id from its path bad, which failed with why, to good.
func useInstead(id, bad, good string, why error) {
	mu.Lock()
	defer mu.Unlock()
	refused[peerAddr{id, bad}] = time.Now().Add(refusedKeep)
	p := peers[id]
	if p == nil || p.Addr != bad {
		return // gone, or already moved on
	}
	q, ok := p.paths[good]
	if !ok {
		return // good was no longer fresh at the last beacon; the next one ranks it
	}
	moved := *p // peers are replaced, never changed in place: others may hold p
	moved.Addr, moved.Link = good, q.link
	peers[id] = &moved
	appendLog(fmt.Sprintf("%s: %s refuses connections (%v); now via %s (%s)", p.Name, bad, why, good, q.link))
}

// progress is one transfer: a row (label, bar, cancel) that writes through to w.
type progress struct {
	w     io.Writer
	dir   direction
	name  string
	path  string       // the local file or folder, for the row's Show/Open link
	peer  string       // display name of the other side
	n     atomic.Int64 // bytes done; read by status while the transfer writes
	of    int64
	conns map[net.Conn]struct{} // connections carrying it (several for a parallel folder copy); guarded by xferMu
	moved atomic.Int64          // when bytes last moved (unix nanoseconds), for the stall watchdog
	// dropWhy is why the watchdog dropped the connections (string), so the
	// transfer's error names the cause instead of "use of closed network connection".
	dropWhy    atomic.Value
	waitLogged atomic.Bool  // the watchdog logged that it is waiting on a reachable peer, this stall
	slowLogged atomic.Int64 // when a slow disk was last logged (unix nanoseconds)
	// cancelled is set by the Cancel button, to tell a user's cancel from a
	// connection that was dropped and should resume.
	cancelled atomic.Bool
	last      time.Time
	bar       *widget.ProgressBar
	row       fyne.CanvasObject
	start     time.Time
	from      int64 // bytes already present when this transfer started
}

// newProgress starts a transfer row: name is what it shows, path the local
// file or folder its link opens.
func newProgress(w io.Writer, c net.Conn, dir direction, name, path, peer string, n, of int64) *progress {
	p := &progress{w: w, conns: map[net.Conn]struct{}{}, dir: dir, name: name, path: path, peer: peer, of: of, from: n, start: time.Now()}
	p.n.Store(n)
	p.moved.Store(time.Now().UnixNano())
	xferMu.Lock()
	xfers[p] = struct{}{}
	if c != nil {
		p.conns[c] = struct{}{}
	}
	xferMu.Unlock()
	if !gui {
		return p
	}
	p.bar = widget.NewProgressBar()
	p.bar.TextFormatter = func() string { return p.status(p.n.Load()) } // done of size, speed, ETA inside the bar
	link := newFileLink(path, name)
	link.Truncation = fyne.TextTruncateEllipsis
	p.row = container.NewBorder(nil, nil,
		fixedWidth(container.NewBorder(nil, nil, widget.NewLabel(fromTo[dir]+" "+peer), nil, link), sampleTransferName),
		widget.NewButton("Cancel", p.cancel),
		container.New(sampleMin{widget.NewLabel(sampleTransferStat).MinSize()}, p.bar))
	fyne.Do(func() { transfers.Add(p.row) })
	return p
}

// cancel is the Cancel button: it marks the transfer cancelled and drops its
// connections.
func (p *progress) cancel() {
	p.cancelled.Store(true)
	xferMu.Lock()
	defer xferMu.Unlock()
	p.dropConns()
}

// dropConns closes every connection of p. Callers hold xferMu.
func (p *progress) dropConns() {
	for c := range p.conns {
		c.Close()
	}
}

// addConn and removeConn track a connection carrying p while it does.
func (p *progress) addConn(c net.Conn) {
	xferMu.Lock()
	defer xferMu.Unlock()
	p.conns[c] = struct{}{}
	p.moved.Store(time.Now().UnixNano())
}

func (p *progress) removeConn(c net.Conn) {
	xferMu.Lock()
	defer xferMu.Unlock()
	delete(p.conns, c)
}

func (p *progress) done() {
	xferMu.Lock()
	delete(xfers, p)
	xferMu.Unlock()
	if gui {
		fyne.Do(func() { transfers.Remove(p.row) })
	}
}

func (p *progress) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.add(int64(n))
	return n, err
}

// add counts n more bytes of the file as done (sent, received or found equal).
// A nil progress counts nothing.
func (p *progress) add(n int64) {
	if p == nil {
		return
	}
	done := p.n.Add(n)
	if n > 0 {
		p.moved.Store(time.Now().UnixNano())
		p.waitLogged.Store(false)
	}
	if gui && (time.Since(p.last) > 100*time.Millisecond || done == p.of) {
		p.last = time.Now()
		v := float64(done) / float64(max(p.of, 1))
		fyne.Do(func() { p.bar.SetValue(v) })
	}
}

// status is the row's text: how much of how much, speed and time left.
func (p *progress) status(done int64) string {
	stat := humanBytes(float64(done)) + " of " + humanBytes(float64(p.of))
	if secs := time.Since(p.start).Seconds(); secs > 0 && done > p.from {
		speed := float64(done-p.from) / secs
		stat += "  " + humanBytes(speed) + "/s  ETA " + (time.Duration(float64(p.of-done)/speed) * time.Second).Round(time.Second).String()
	}
	return stat
}

func humanBytes(b float64) string {
	for _, u := range []string{"B", "KB", "MB", "GB", "TB"} {
		if b < 1000 {
			return fmt.Sprintf("%.1f %s", b, u)
		}
		b /= 1000
	}
	return fmt.Sprintf("%.1f PB", b)
}

// send writes a JSON header line then streams body (if any) over one TCP connection.
// For files the receiver first answers with the byte offset it already has (resume).
func send(p *peer, h header, body *os.File) error {
	c, err := dialPeer(p)
	if err != nil {
		return err
	}
	defer c.Close()
	h.Stream = body != nil
	if err := json.NewEncoder(c).Encode(h); err != nil {
		return err
	}
	if body == nil {
		return nil
	}
	var off fileOffer
	dec := json.NewDecoder(c)
	if err := dec.Decode(&off); err != nil {
		return err
	}
	if off.Stream {
		setWaiting(body, nil)
		pr := newProgress(c, c, sending, h.Name, body.Name(), p.Name, 0, h.Size)
		defer pr.done()
		// The block sums follow the offer at once; the decoder may hold some.
		_, err := deltaSend(io.MultiReader(dec.Buffered(), c), c, body, h.Size, pr)
		if pr.cancelled.Load() {
			return errCancelled
		}
		return pr.dropCause(err)
	}
	if _, err := body.Seek(off.Offset, io.SeekStart); err != nil {
		return err
	}
	setWaiting(body, nil) // connected: from here it shows as a running transfer
	pr := newProgress(c, c, sending, h.Name, body.Name(), p.Name, off.Offset, h.Size)
	defer pr.done()
	_, err = io.Copy(pr, body)
	if pr.cancelled.Load() {
		return errCancelled
	}
	return pr.dropCause(err)
}

var errCancelled = errors.New("cancelled")

// fileOffer is a file receiver's first reply: Stream when the delta copy
// follows, or for a sender without it the bytes it already has (Offset).
type fileOffer struct {
	Offset int64 `json:"offset"`
	Stream bool  `json:"stream,omitempty"`
}

// How long a send keeps trying to reach its peer again without making progress.
// Long enough for both machines to change Wi-Fi network (hotspot mode).
const resumeWindow = 2 * time.Minute

// sendFileRetry resumes automatically on failure; a manual re-send also resumes.
// The peer is looked up by ID on every attempt, so the send follows it to a new
// address.
func sendFileRetry(to *peer, h header, f *os.File) error {
	deadline := time.Now().Add(resumeWindow)
	var reached int64
	for waiting := false; ; time.Sleep(2 * time.Second) {
		p, err := findPeer(to.ID)
		if err == nil {
			if err = send(p, h, f); err == nil || errors.Is(err, errCancelled) {
				setWaiting(f, nil)
				return err
			}
		}
		if pos, _ := f.Seek(0, io.SeekCurrent); pos > reached { // progress: start a new window
			reached, waiting = pos, false
			deadline = time.Now().Add(resumeWindow)
		}
		if time.Now().After(deadline) {
			setWaiting(f, nil)
			return err
		}
		setWaiting(f, &transferInfo{Name: h.Name, Dir: sending, State: xferWaiting, Peer: to.Name, Done: reached, Size: h.Size, Started: time.Now()})
		if !waiting {
			waiting = true
			appendLog(fmt.Sprintf("%s interrupted, resuming when the peer is reachable: %v", h.Name, err))
		}
	}
}

// A transfer that moves no bytes for stallTimeout while its peer is no longer
// heard at the connection's address is on a dead connection: the peer changed
// network or vanished, which TCP alone takes minutes to notice. While the peer
// is still heard there, the stall is a slow disk on one side (a cheap SSD
// stops writing for seconds once its cache is full), so the watchdog waits,
// up to hardStall.
var ( // vars: tests shorten them
	stallTimeout = 10 * time.Second
	hardStall    = 2 * time.Minute
)

// slowDisk: one block read or write taking this long is logged as the cause of
// a slow or stalled transfer.
const slowDisk = 2 * time.Second

// diskIO runs one block read or write of transfer p and logs it when the disk
// took slowDisk or longer, at most every 30 s per transfer.
func (p *progress) diskIO(what string, off int64, op func() error) error {
	t := time.Now()
	err := op()
	if d := time.Since(t); d >= slowDisk && p != nil {
		now, last := time.Now().UnixNano(), p.slowLogged.Load()
		if now-last > int64(30*time.Second) && p.slowLogged.CompareAndSwap(last, now) {
			appendLog(fmt.Sprintf("%s: this machine's disk took %s to %s one block at %s; the transfer waits for it", p.name, d.Round(time.Millisecond), what, humanBytes(float64(off))))
		}
	}
	return err
}

// heardIPs are the addresses (without zone) every peer was heard at within
// pathFresh.
func heardIPs() map[string]bool {
	mu.Lock()
	defer mu.Unlock()
	out := map[string]bool{}
	for _, p := range peers {
		for a, q := range p.paths {
			if time.Since(q.seen) < pathFresh {
				out[strings.SplitN(a, "%", 2)[0]] = true
			}
		}
	}
	return out
}

// watchStalls drops the connections of every transfer stalled on a dead
// connection, so it resumes over whatever network reaches the peer now.
func watchStalls() {
	for ; ; time.Sleep(2 * time.Second) {
		heard := heardIPs()
		xferMu.Lock()
		for p := range xfers {
			idle := time.Since(time.Unix(0, p.moved.Load()))
			if len(p.conns) == 0 || idle <= stallTimeout {
				continue
			}
			var gone []string
			for c := range p.conns {
				if t, ok := c.RemoteAddr().(*net.TCPAddr); ok && !heard[t.IP.String()] {
					gone = append(gone, t.IP.String())
				}
			}
			why := ""
			switch {
			case len(gone) > 0:
				why = fmt.Sprintf("no bytes for %s and %s is no longer heard at %s", idle.Round(time.Second), p.peer, strings.Join(gone, ", "))
			case idle > hardStall:
				why = fmt.Sprintf("no bytes for %s although %s is still reachable", idle.Round(time.Second), p.peer)
			default:
				if !p.waitLogged.Swap(true) {
					appendLog(fmt.Sprintf("%s: no bytes for %s, but %s is still reachable; waiting (a slow disk on either side?)", p.name, idle.Round(time.Second), p.peer))
				}
				continue
			}
			appendLog(p.name + " stalled: " + why + "; dropping its connections so it resumes")
			p.dropWhy.Store(why)
			p.moved.Store(time.Now().UnixNano()) // once per stall
			p.dropConns()
		}
		xferMu.Unlock()
	}
}

// dropCause wraps err, a transfer's failure, with why the watchdog dropped its
// connections, if it did.
func (p *progress) dropCause(err error) error {
	if why, ok := p.dropWhy.Load().(string); ok && err != nil {
		return fmt.Errorf("%w (connection dropped: %s)", err, why)
	}
	return err
}

// interruptTransfers drops the connection of every running transfer, so both
// sides notice at once and the senders resume over the current network.
func interruptTransfers() {
	xferMu.Lock()
	defer xferMu.Unlock()
	for p := range xfers {
		p.dropConns()
	}
}

// One receiver per .part file. A sender that lost its connection reconnects
// while the old receiver may still be waiting on the dead one.
type receiver struct {
	c    net.Conn
	done chan struct{}
}

var (
	recvMu    sync.Mutex
	receivers = map[string]*receiver{}
)

// claimPart makes c the only receiver of part, ending a previous one first.
// The returned func releases the claim.
func claimPart(part string, c net.Conn) func() {
	r := &receiver{c: c, done: make(chan struct{})}
	for {
		recvMu.Lock()
		old := receivers[part]
		if old == nil {
			receivers[part] = r
			recvMu.Unlock()
			return func() {
				recvMu.Lock()
				delete(receivers, part)
				recvMu.Unlock()
				close(r.done)
			}
		}
		recvMu.Unlock()
		old.c.Close()
		<-old.done
	}
}

func handle(c net.Conn) {
	defer c.Close()
	r := bufio.NewReaderSize(c, 1<<20)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var h header
	if json.Unmarshal(line, &h) != nil {
		return
	}
	switch h.Type {
	case "chat":
		appendLog(h.From + ": " + h.Text)
	case "control":
		handleControl(c, r, h)
	case "hotspot":
		handleHotspot(c, h)
	case "disk":
		handleDisk(c)
	case "file":
		dir := downloadsDir()
		name := filepath.Clean(filepath.FromSlash(h.Name)) // trust boundary: must stay inside Downloads
		if name == "." || name == "" || h.Size < 0 || filepath.IsAbs(name) || strings.HasPrefix(name, "..") {
			name = filepath.Base(h.Name)
		}
		if _, err := time.Parse(xferLayout, h.Xfer); subfolder && err == nil { // parse ok => digits/dashes only, safe as a dir name
			name = filepath.Join(h.Xfer, name)
		}
		part := filepath.Join(dir, name+".part")
		defer claimPart(part, c)()
		os.MkdirAll(filepath.Dir(part), 0o755)
		f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			appendLog("error: " + err.Error())
			return
		}
		var have int64
		if st, _ := f.Stat(); st != nil {
			have = min(st.Size(), h.Size)
		}
		offer := fileOffer{Offset: have, Stream: h.Stream}
		if !h.Stream { // old sender: plain resume from the end of the partial file
			f.Truncate(have)
			f.Seek(have, io.SeekStart)
		}
		if writeReply(c, offer) != nil {
			f.Close()
			return
		}
		appendLog(fmt.Sprintf("receiving %s (%s) from %s, %s already here", name, humanBytes(float64(h.Size)), h.From, humanBytes(float64(have))))
		t := time.Now()
		var n int64
		var pr *progress
		if h.Stream {
			pr = newProgress(f, c, receiving, name, part, h.From, 0, h.Size)
			n, err = deltaRecv(r, c, f, h.Size, pr)
		} else {
			pr = newProgress(f, c, receiving, name, part, h.From, have, h.Size)
			n, err = io.CopyN(pr, r, h.Size-have)
			if err == nil && n != h.Size-have {
				err = io.ErrUnexpectedEOF
			}
		}
		pr.done()
		f.Close()
		if err != nil {
			appendLog(fmt.Sprintf("%s from %s interrupted, will resume: %v", name, h.From, pr.dropCause(err)))
			return
		}
		path := filepath.Join(dir, name)
		for i := 1; ; i++ { // don't overwrite
			if _, err := os.Stat(path); err != nil {
				break
			}
			ext := filepath.Ext(name)
			path = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext))
		}
		if err := os.Rename(part, path); err != nil {
			appendLog("error: " + err.Error())
			return
		}
		appendFileLog("saved ", path, fmt.Sprintf(" in %s (%s/s)", time.Since(t).Round(time.Millisecond), humanBytes(float64(n)/time.Since(t).Seconds())))
		if isUpdateFile(h.Name) {
			if !passOK(h.Pass) {
				appendLog("not installing " + path + " as an update: needs remote control on and the sender's passphrase")
				return
			}
			appendLog("remote update from " + h.From)
			if err := installUpdateFile(path); err != nil {
				appendLog("update failed: " + err.Error())
				return
			}
			restartSoon()
		}
	}
}
