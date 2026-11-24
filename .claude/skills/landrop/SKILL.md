---
name: landrop
description: Drive and deploy LANdrop across the LAN through its MCP server (http://127.0.0.1:7788) - list peers, run commands, copy files, check which build runs where, and upgrade LANdrop on this Mac or on remote peers (self-update). Use for "deploy/update LANdrop", "which version runs on X", "run X on <peer>", or any remote task on a LANdrop machine.
---

# LANdrop operations

LANdrop's running app serves MCP on `http://127.0.0.1:7788` (localhost only),
registered in Claude Code as server `landrop`: call its tools directly
(`mcp__landrop__<tool>`), never through curl or a helper script. If they are
missing, LANdrop is not running here or the server is not registered
(`claude mcp add --scope user --transport http landrop http://127.0.0.1:7788`).
A peer obeys control requests only with **Allow Remote Control** on and the
same **passphrase** as this machine. Peers: `list_peers`; the id is
`HOST-<pid>` and changes on every restart, so address peers by **name**
(e.g. `Zephyr`) unless two instances briefly overlap after a restart. Each peer's `link` says
whether LANdrop reaches it `wired` or `wireless`; a cable path (even a direct
cable with only link-local addresses) wins automatically within ~2 s, running
transfers stay on the path they started on.

## Tools

`list_peers`, `status` (incl. `build`), `log`, `exec`, `launch_app`,
`screenshot`, `send_input`, `focus_window`, `windows`, `area_color`,
`read_text`, `wait_area`, `wait_window`, `clipboard`, `open_screen`, `push`,
`pull`, `send_file`, `hotspot`, `disk_free`, `update_peer`.

Every tool that targets machines takes `peers`, a list of names (one peer =
a list of one). It runs on all of them in parallel and replies
`{"results": [{"peer", "result" | "error"}, ...]}` in the given order; one
unknown name fails the whole call. Typed results (`windows`, `area_color`,
`wait_area`) come back as `result`; a refused or failed op as `error`. `status`, `log`, `disk_free`, `clipboard`
and the GUI tools (`screenshot`, `send_input`, `focus_window`, `windows`,
`area_color`, `read_text`, `wait_area`, `wait_window`) also accept this machine's own name, and empty `peers` = this machine only.
All builds at once: `status {"peers": ["AirForceOne", "Workhorse", "Zephyr"]}`.
`pull` to several peers puts each copy in `local/<peer name>`.

- Window selector: GUI tools take `window: {id?, pid?, app?, title?}` (app
  like `"GRW.exe"`, case-insensitive, `.exe` optional; title a substring),
  looked up on every call (front-most shown match), so `{app: ...}` survives
  game restarts. `windows {id?, pid?, app?, title?}` (flat) lists id, title, app, pid, frame, `state`,
  `focused`, `scale` (DPI) and `elevated`.
- Capture: `screenshot {window, rect?, zoom?, count?, interval_ms?}` takes the
  window's own pixels (WGC/PrintWindow on Windows, ScreenCaptureKit on macOS
  14+), even when covered; `from_screen: true` copies the screen instead.
  Minimized windows cannot be captured: `focus_window` first. `rect` is in
  pixels from the window's top-left; `count` up to 20 gives a burst.
- Focus: `focus_window {window, minimize_others?}` → `focused`, `method`,
  `refused` (Windows blocks focus stealing). Games take input only focused.
- Input: `send_input` with `mouse` (move, click, double, down/up, scroll) at
  `x`,`y` = 0..1 of `display`, or with `window` pixels inside it; `key`
  (`key_mode: scan` = hardware scan codes, needed by games; `key_action`
  press/down/up, `hold_ms`, `key_gap_ms`), `text`. `background: true` posts
  to `window` without focusing it (Windows only; many games ignore it).
  Input into an `elevated` window needs `status.elevated` true.
- Scripts: `send_input {steps: [...]}` runs the steps in order on the machine
  itself (timing independent of the network), each after its `delay_ms`
  (0..60000; a step with only `delay_ms` just waits). Any step may be a key,
  text or mouse action, so clicks chain like keys, and `capture: true` takes a
  screenshot there (returned in order):
  `[{mouse: click, window: {app: "GRW.exe"}, x: 40, y: 20}, {delay_ms: 500, capture: true, window: {app: "GRW.exe"}}]`.
  Stops at the first failing step. The kill switch ends a running script.
- Text: `read_text {window, rect?, zoom?}` (OCR) → `text` and `lines` with
  `words`, each `x,y,w,h` relative to the window: click a word at x+w/2, y+h/2.
- Colours: `area_color` gives the dominant/top colours as `#rrggbb` + share.
- Waits: `wait_area {until: change | color (color, share) | text | text_gone (text)}`
  and `wait_window {window, until: appears | gone | focused}` block on the
  machine until met (`met`) or `timeout` (≤ 540 s).
- `clipboard {peers, text?}` reads, or sets then reads, the text clipboard.
- `open_screen {peers}` opens a viewer window here, for the human; empty peers or this machine's name shows its own screen (in process, no remote-control gate).
- `push`/`pull` are delta copies patched in place; `sent` in the
  reply is what crossed the network (0 = already identical).
  Both take folders too: `mode` `additive` (default, never deletes) or
  `mirror` (exact copy, deletes extras); reply adds `files`, `skipped`,
  `removed`. Same size + mtime = skipped unless `checksum: true`;
  `connections` (default 4, 1..16) sets parallelism.
  They run detached: the reply is the started job (`id`, `state: running`)
  per peer. Poll `status` (this machine) and find the job in `sync_jobs` by
  `id`: `done` with `result` (n, sent, files, skipped, removed) or `failed`
  with `error`. While bytes move, `transfers` shows progress (a folder is
  one row); the compare/hash phase before that shows only as `running`.

## Which build runs where

`status` (no peers = this machine, or `{"peers": ["<name>", ...]}`) returns
`build`: `<git commit> <commit time>`, plus ` dirty` if built from a tree with
uncommitted changes. Compare with `git log --oneline -1`. The gateway (this
Mac) must itself run a build that knows the `build` field, or the field is
dropped when it relays a peer's status.

## Building release binaries

Build from a clean worktree of the commit, so the build id is not `dirty`:

```bash
git worktree add --detach /tmp/lw HEAD && cd /tmp/lw
go build -ldflags "-s -w" -o dist/landrop .                                   # macOS arm64
GOOS=windows GOARCH=amd64 CGO_ENABLED=1 CC=x86_64-w64-mingw32-gcc \
  go build -ldflags "-H windowsgui -s -w" -o dist/landrop.exe .               # Windows (slow: cgo)
```

The app ID is fixed in code (`appID` in main.go = FyneApp.toml ID), so plain
`go build` binaries keep their preferences (name, passphrase, remote toggle).
Never remove that: a binary with another ID starts with remote control off and
an empty passphrase, and a remote peer is then unreachable.

## Deploying

**This Mac** (`/Applications/LANdrop.app`): quit LANdrop, copy `dist/landrop`
to `LANdrop.app/Contents/MacOS/landrop`, `codesign --force --sign -
/Applications/LANdrop.app`, `open /Applications/LANdrop.app`. Each new
unsigned binary loses Screen Recording/Accessibility on macOS.

**A peer** (Windows or Mac): `update_peer {"peers": ["<name>"], "local": "<path
to binary for the peer's OS>"}`. The peer verifies the binary, swaps it (old
kept as `<exe>.old` until the new one starts), restarts and reappears under a
new id within ~5 s; the old instance may still answer `status` for 10-20 s,
so wait until `list_peers` shows a new id, then check `status` → `build`. Equivalent without MCP:
send a file named `landrop.exe` / `landrop` to the peer (passphrase gated).

**A peer too old for `update_peer`**: `push` the new exe next to the old
one, `push` a PowerShell script, start it detached so it survives LANdrop
being killed:
`powershell -NoProfile -Command "Start-Process powershell -WindowStyle Hidden -ArgumentList '-NoProfile -ExecutionPolicy Bypass -File C:\path\deploy.ps1'"`.
The script: sleep 2 s, `Stop-Process` landrop, then **rename** the running exe
away and the new one into place (rename works while the file is still locked;
`Move-Item -Force`/`Copy-Item` over it fail on Windows PowerShell 5.1), roll
back on error, and always `Start-Process` the exe again so the peer comes back.

## Gotchas

- `exec`: `line` reaches the peer's shell verbatim. Pick the shell with
  `shell` (Windows: cmd default, powershell, pwsh; macOS: sh default, zsh,
  bash, pwsh). PowerShell runs `line` as a temp .ps1 (multi-line, quotes and
  pipes safe, plain-text errors). In cmd, `|` `&` `^` are cmd's own. `argv`
  (JSON array) runs a program with no shell at all. Locally, pass the JSON
  from a heredoc so your own shell does not eat quotes.
- Screen sharing sends nothing while the remote screen is still; a probe
  must treat a read timeout as "no change", not as failure.
- Find a Windows peer's LANdrop port:
  `Get-NetTCPConnection -State Listen -OwningProcess (Get-Process landrop).Id`.
- Windows screen-sharing input needs LANdrop elevated on some machines:
  unelevated, SendInput/SetCursorPos silently do nothing (log shows events
  arriving, cursor never moves). Run it from a logon scheduled task with
  "highest privileges" (`schtasks /create /tn LANdrop /sc onlogon /rl highest /it`),
  not the HKCU Run key. Zephyr is set up this way.
