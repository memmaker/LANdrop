# Hotspot mode — checklist

**Goal:** one "Hotspot" button. Pressing it moves every LANdrop machine off the
router onto a direct Wi-Fi link for fast transfers; pressing it again moves
everyone back. Running transfers resume across both switches.

**How:** one machine (the *host*) turns on a hotspot and tells all peers to join
it (the *clients*); when it stops the hotspot, clients fall back to their own
Wi-Fi network by themselves. Requests are honoured only with the shared
passphrase.
- A Windows host uses Windows Mobile Hotspot, stays on the router and shares its
  internet.
- A macOS host uses CoreWiFi's private access point. It leaves the router while
  hosting (no internet unless wired) and hands out no IPv4, so peers talk IPv6
  link-local there.
- The button hosts on this machine, or on the selected peer if one is selected.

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
- [x] Windows as client: temporary hidden WPA2 profile + `netsh wlan connect`
- [x] macOS as host (`CWFInterface startHostAPModeWithConfiguration:`, security
      type 16 = WPA2 Personal; access point on `ap1`)
- [x] IPv6 link-local discovery, IPv4 preferred while it works
- [x] Live test Mac hosting, ZEPHYR client, 2026-11-18: 1 GB sent across both
      switches, SHA-256 identical; ZEPHYR on the hotspot 6 s after the request;
      hotspot mode 90 MB/s against 14-16 MB/s in router mode
- [ ] Not tested: more than one client, Windows joining a Windows host, a Mac
      joining a Mac host, transfers towards the Mac
- [ ] macOS host with the router link kept. Findings on macOS 26.5.2, 2026-11-18:
      access point and router client are mutually exclusive in Apple's driver.
      With the access point up (`en0` inactive, CoreWiFi opMode 8), a private
      auto-join request is accepted but does nothing, an explicit associate to
      the router's known profile returns EINVAL, and no bridgeMode/bridgeType of
      `CWFHostAPConfiguration` changes that. Wi-Fi Aware is unavailable on macOS;
      AWDL is Apple-only.
- [ ] Peers that appear after the hotspot started are not invited

Tests switch the Mac's network, which cuts an agent's own connection: run them
unattended with a script that always switches back and writes a log.
