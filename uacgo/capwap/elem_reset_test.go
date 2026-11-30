package capwap

import (
	"bytes"
	"testing"
)

func TestPrivResetMaskRoundtrip(t *testing.T) {
	v, err := ParsePrivResetMask([]byte{0, 0, 0, 1})
	if err != nil || v != 1 {
		t.Fatalf("reset mask: %v %v", v, err)
	}
	if !bytes.Equal(v.AssembleValue(), []byte{0, 0, 0, 1}) {
		t.Fatal("reset mask assemble")
	}
	if _, err := ParsePrivResetMask([]byte{0, 0, 1}); err == nil {
		t.Fatal("short reset mask accepted")
	}
}
