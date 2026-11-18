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
- [x] Beacons also sent directly to known peers (routers drop multicast for ~1.5 min after a re-join)
- [x] Sends follow a peer to its new address; one receiver per `.part`
- [x] Stall watchdog: a transfer that moves no bytes for 10 s is reconnected
- [x] Hotspot protocol (`host`, `join`, `leave`, `stop`), passphrase-gated
- [x] Windows host: Mobile Hotspot via WinRT (PowerShell)
- [x] macOS client: join via `networksetup`
- [x] Hotspot button; MCP tools `status` (with `wifi_mode`), `log`, `hotspot`, `send_file`
- [x] Live test Mac <-> ZEPHYR, 2026-11-18: 1.5 GB sent across router->hotspot and
      hotspot->router switches, SHA-256 identical both times
- [x] Speed, Mac -> ZEPHYR: router mode 16-17 MB/s, hotspot mode 37-83 MB/s
- [ ] Windows as client (`netsh wlan`): needed for more than one Windows machine
- [ ] macOS as host. Findings on macOS 26.5.2 (Apple Silicon), 2026-11-18:
      - `-[CWInterface startHostAPModeWithSSID:securityType:channel:password:error:]`
        (private CoreWLAN) starts an access point without root; `securityType` 2
        works, 0 and 4 return EINVAL. `stopHostAPMode` ends it.
      - The access point runs on the virtual interface `ap1`, which gets an IPv6
        link-local address but no IPv4 and no DHCP server: clients need IPv6
        link-local discovery/transfers, or a DHCP server (root).
      - Access point and router client are mutually exclusive: `en0` goes
        inactive (CoreWiFi opMode 8). With the access point up, a private
        auto-join request is accepted but does nothing and an explicit associate
        to the router's known profile returns EINVAL. So the Mac has no internet
        while hosting unless it is wired.
      - Wi-Fi Aware is marked unavailable on macOS in the SDK; AWDL (AirDrop) is
        Apple-only. Neither reaches Windows.
- [ ] Peers that appear after the hotspot started are not invited

Tests switch the Mac's network, which cuts an agent's own connection: run them
unattended with a script that always switches back and writes a log.
