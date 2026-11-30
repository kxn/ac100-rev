package capwap

import "testing"

func TestParsePrivMultiLinkElements(t *testing.T) {
	if v, err := ParsePrivAPSwitchLink([]byte{0, 0, 0, 1}); err != nil || v != 1 {
		t.Fatal(v, err)
	}
	if _, err := ParsePrivAPSwitchLink([]byte{0, 1}); err == nil {
		t.Fatal("short 0x40 accepted")
	}
	b := [16]byte{1, 2, 3}
	if v, err := ParsePrivAPConfigChecksum(b[:]); err != nil || v != b {
		t.Fatal(v, err)
	}
	if _, err := ParsePrivAPConfigChecksum(make([]byte, 15)); err == nil {
		t.Fatal("short 0x41 accepted")
	}
}
