# LANdrop

AirDrop with chat, for any LAN, on macOS and Windows. One small native binary, no server, no accounts.

- **Discover** every other computer on the LAN running LANdrop (UDP multicast).
- **Chat** with any of them (direct TCP).
- **Send files and folders** as fast as the network allows: raw TCP stream, resumable, with a progress bar and cancel button per transfer. Drag and drop onto the window or use the file dialog. Received files land in `~/Downloads`. A dropped folder is mirrored to `~/Downloads/<folder>` on the peer (files there that the source lacks are removed), so the peer needs remote control on and the same passphrase.

## Use

Start `landrop` on two or more machines on the same network. It starts in the system tray (menu bar on macOS): choose Show LANdrop there to open the window; closing the window hides it again, Quit in the tray menu ends it. Select a computer on the left, then type a message and press Enter, or drop files or folders on the window. Type `/name Alice` to change how you appear to others (the hostname is the default; the name is remembered).

## Build

Requires Go and a C compiler (Xcode command line tools on macOS, MSYS2/MinGW on Windows).

```sh
go build -o landrop .
go test ./...
# Windows from macOS (mingw-w64):
GOOS=windows GOARCH=amd64 CGO_ENABLED=1 CC=x86_64-w64-mingw32-gcc go build -ldflags "-H windowsgui" -o landrop.exe .
```

Build releases from a clean checkout (`git worktree add --detach /tmp/lw HEAD`):
`status` reports the build as commit and time, marked `dirty` if built from
uncommitted changes. To put a build into the Mac app: quit LANdrop, copy it to
`LANdrop.app/Contents/MacOS/landrop`, `codesign --force --sign - LANdrop.app`,
reopen. Peers: `update_peer` (see Self-update). The app ID is fixed in code
(`appID` in main.go), so any build keeps its preferences (name, passphrase,
remote-control toggle).

Prebuilt binaries: [Releases](../../releases). `latest` tracks the main branch. The macOS app is unsigned: right-click, Open on first launch, or `xattr -dr com.apple.quarantine LANdrop.app`.

## Agent control (optional)

An LLM agent can orchestrate the machines on your LAN through LANdrop. The
running app serves an MCP server on `http://127.0.0.1:7788` (localhost only,
never reachable from the network). Point any MCP-capable agent at that URL,
e.g. `claude mcp add --scope user --transport http landrop http://127.0.0.1:7788`.
The server describes itself (instructions and per-tool descriptions).

Tools: `list_peers`, `status` (running transfers and exec jobs of this machine
or a peer), `log` (a machine's log lines), `hotspot` (switch the LAN to hotspot mode or back), `send_file`
(resumable send to a peer's Downloads), `exec` (run a shell command), `launch_app`, `screenshot`,
`send_input` (mouse, text, virtual-key or scan-code keys, timed scripts with
screenshots), `focus_window`, `windows`, `area_color`, `read_text` (OCR with word
positions), `wait_area` (until an area changes, turns a colour or shows/loses a
text) and `wait_window` (until a window appears, goes or gets focus); GUI tools
target a window by `{id, pid, app, title}` and capture its own pixels, `push` and `pull` (copy a
file to or from a peer at an explicit path). Installing software is `exec` with
`winget`/`brew`, optionally after `push` of an installer.

Each target machine runs a request only when **both** hold:

- its **Allow Remote Control** toggle is on (off by default), and
- the **shared passphrase** matches. Set the same passphrase on every machine
  you want to control. It is sent in cleartext — this is for trusted LANs only.

While the toggle is on, a banner warns that the machine is controllable and
shows the running op; its **Kill switch** turns remote control off and cancels
any running command. The main log records every remote request and its sender.

macOS permissions (granted per app signature, so an unsigned rebuild loses
them): **Screen Recording** for `screenshot` and `read_text`, **Accessibility** for
`send_input`. Both are requested the first time they are used, under System
Settings › Privacy & Security.

## Self-update

Upgrade any LANdrop in place, no hands on the far machine:

- **MCP:** `update_peer` with the new binary (`landrop.exe` for Windows, the
  `landrop` executable from `LANdrop.app/Contents/MacOS` for macOS).
- **Drop:** send a file named `landrop.exe` (Windows peer) or `landrop` (Mac
  peer) like any other file.

Either way the peer needs **Allow Remote Control** on and the same
passphrase; otherwise a dropped binary is just saved in Downloads. The peer
checks the file is an executable for its OS, swaps it in (keeping the old one
as `.old` until the new one starts), and restarts. It reappears in the peer
list within seconds. On macOS an unsigned rebuild loses Screen Recording and
Accessibility, which then need granting again.

Received files in the log are links: click one to **Show** it in
Finder/Explorer or **Open** it.

## Screen sharing

Select a peer and press **Screen…** to see its primary display in a new window
and drive it with your mouse and keyboard, like VNC. The peer must allow remote
control with the same passphrase; its banner shows the session and the
**Kill switch** ends it.

The peer captures only what changed: ScreenCaptureKit on macOS, DXGI Desktop
Duplication on Windows 8+ (GDI on Windows 7), so an idle screen costs nothing.
Changed 128 px tiles go out on a TCP connection of their own, lossless when
they hold few colours (text, UI), JPEG otherwise. The peer's pointer shape
becomes your own pointer, so pointing has no lag.

Keys are sent by physical position (US layout), so on a Windows peer Cmd is
the Windows key, not Ctrl. macOS peers need **Screen Recording** and
**Accessibility**. A live check of the capture on this machine:
`LANDROP_LIVE_CAPTURE=1 go test -run Live .`

Keys travel as physical scancodes, so the host's keyboard layout decides the
character. The text clipboard is shared both ways while a session is open. A
Windows host with HDR on is captured in float and tone-mapped to SDR at the
display's "SDR content brightness"; without HDR the capture is unchanged.
On Windows, injected input may need LANdrop running elevated (logon task with
highest privileges).

## Delta copy

Every transfer (drops, `push`, `pull`) is a delta copy: the receiver
streams hashes of the 1 MiB blocks it already has while the sender hashes its
own at the same time, the sender sends only blocks that differ, and the file is
patched in place. An interrupted transfer resumes the
same way, and re-copying an unchanged file sends nothing.

`push`/`pull` also take a folder. `mode` picks how:

- `additive` (default): creates and updates files, never removes anything on
  the destination. A file on one side that is a folder on the other is an error.
- `mirror`: also removes what the source lacks (and replaces type conflicts),
  so both trees end identical. Only differing blocks cross the network.

`push`/`pull` skip a file whose destination has the same size and
modification time (within 2 s); copied files get the source's time, so a
second run over an unchanged tree only scans. `checksum: true` compares every
file by block hash instead. Files go over `connections` parallel connections
(default 4, 1 = one at a time), each carrying many files.

Symlinks and special files are skipped.

## Hotspot mode

The **Hotspot** button moves every LANdrop machine off the Wi-Fi router onto a
direct Wi-Fi link, for long transfers; **Stop Hotspot** moves everyone back.
Running transfers resume across both switches. Either button works from any
machine.

The machine where the button is pressed hosts the hotspot; select a peer first
to make that peer host instead.

- **Windows host:** Windows Mobile Hotspot, with the SSID and key set in Windows
  Settings. The host stays on the router and shares its internet with the
  clients.
- **macOS host:** an access point with a fresh name and key per session. The Mac
  leaves the router while it hosts, so it has no internet unless it is wired.
  This uses a private macOS framework (CoreWiFi) and may break with a macOS
  update.

Machines honour hotspot requests only when the **shared passphrase** matches
(the "Allow Remote Control" toggle is not needed). Clients have no route to
other machines on the router's network while hotspot mode is on.

## How it works

Each instance announces itself on `239.77.77.77:7777` every two seconds and listens on a random TCP port. A transfer is one TCP connection: a JSON header line, then the receiver replies with the byte offset it already has in its `.part` file, then the sender streams the rest. No encryption: use it only on networks you trust.
