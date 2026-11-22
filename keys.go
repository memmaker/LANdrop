package main

// pcScan is a physical key as a PC set-1 scancode, the wire format for keys in
// screen sharing. Extended keys (E0 prefix) have pcExtended set.
type pcScan uint16

const pcExtended pcScan = 0x100
