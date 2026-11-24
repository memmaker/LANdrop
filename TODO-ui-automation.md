# UI automation round 2 — handover checklist

Goal: make LANdrop's MCP GUI tools drive Windows games reliably (Felix's list,
items 1-11). Windows first; macOS gets the same tools where cheap, else a clear
"not supported on macOS" error. Verify on the Windows peers (Workhorse, Zephyr)
via update_peer + MCP. Delete this file when everything is ticked.

Decisions:
- Window target is an object `window: {id?, pid?, app?, title?}`, resolved on
  every call (front-most visible match). Replaces the bare window id.
- Own-pixel window capture: Windows.Graphics.Capture in C (WinRT loaded
  dynamically, Win7 build must still start), fallback PrintWindow(PW_RENDERFULLCONTENT).
  macOS: ScreenCaptureKit single-window screenshot.
- OCR: Windows.Media.Ocr through one persistent hidden PowerShell helper
  (PS 5.1 projects WinRT); macOS: Vision.
- Positions everywhere relative to the selected window/display, screen units.

- [x] 4  window selector {id,pid,app,title}, fresh per call
- [x] 2  focus_window (restore, raise, focus; report refusal; minimize_others fallback)
- [x] 10 elevated in status and per window
- [x] 9  window scale (DPI); input on any display
- [x] 1  own-pixel window capture (WGC + PrintWindow fallback; mac SCK)
- [x] 3  key_mode scan|vk, press/down/up, hold_ms, key_gap_ms
- [x] 8  background input (PostMessage) to a window without focus
- [ ] 5  read_text (OCR) with positions
- [ ] 6  wait_area until=text / text_gone
- [ ] 7  wait_window until=appears|gone|focused
- [x] 11 capture inside steps; screenshot burst (count, interval_ms)
- [x] MCP descriptions + instructions + landrop skill + README
- [x] deploy Mac + peers (build ccd OCR fix); verified on Workhorse: own-pixel
      capture of covered GRW, read_text, wait_area text, wait_window focused, status.elevated
- [ ] verify focus_window, key_mode scan/hold, background input, minimize_others
      (each disturbs a peer's session: ask first)
- [ ] LANdrop's own (covered, Fyne GL) window captured white with black right/bottom
      bars: check whether WGC or PrintWindow ran and the frame offset
