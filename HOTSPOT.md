# Hotspot mode — checklist

**Goal:** one "Hotspot" button. Pressing it moves every LANdrop machine off the
router onto a direct Wi-Fi link for fast transfers; pressing it again moves
everyone back. Running transfers resume across both switches.

**How:** a Windows machine (the *host*) turns on Windows Mobile Hotspot and tells
all peers to join it (the *clients*). macOS cannot host (no Wi-Fi Direct, no
API to create a network), so a Mac asks a Windows peer to host. When the host
stops the hotspot, clients fall back to their own Wi-Fi network by themselves.
Requests are honoured only with the shared passphrase.

**Terms:** *router mode* = normal; *host* = runs the hotspot; *client* = joined
a peer's hotspot. `wifi_mode` in MCP `status`: `router`, `hotspot-host`,
`hotspot-client`.

- [x] Restore `/name` at startup
- [x] Discovery on every network interface (host is on router and hotspot at once)
- [x] Sends follow a peer to its new address; one receiver per `.part`
- [x] Hotspot protocol (`host`, `join`, `leave`, `stop`), passphrase-gated
- [x] Windows host: Mobile Hotspot via WinRT (PowerShell) — code only, not run yet
- [x] macOS client: join via `networksetup` — code only, not run yet
- [x] Hotspot button; `wifi_mode` in MCP `status`
- [ ] Live test Mac <-> ZEPHYR: switch, resume, switch back
- [ ] Speed: router mode vs hotspot mode
- [ ] Windows as client (needs a second Windows machine to test)
