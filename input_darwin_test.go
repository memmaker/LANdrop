package main

import "testing"

// The Mac host inverts the table, so two Mac keys on one scancode would lose one.
func TestMacKeyTableRoundTrip(t *testing.T) {
	for mac, pc := range macToPC() {
		if back := pcToMac()[pc]; back != mac {
			t.Errorf("mac %d -> pc %#x -> mac %d", mac, pc, back)
		}
	}
	if pc, _ := localToPC(56); pc != 0x2A { // left Shift
		t.Errorf("left shift = %#x", pc)
	}
}
