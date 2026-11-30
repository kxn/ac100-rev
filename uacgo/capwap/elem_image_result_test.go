package capwap

import (
	"bytes"
	"testing"
)

func TestPrivImageResultRoundtrip(t *testing.T) {
	v, err := ParsePrivImageResult([]byte{0, 0, 0, 7})
	if err != nil || v != 7 {
		t.Fatalf("parse image result = %v, %v", v, err)
	}
	if !bytes.Equal(PrivImageResult(7).AssembleValue(), []byte{0, 0, 0, 7}) {
		t.Fatal("image result assembly mismatch")
	}
	for _, bad := range [][]byte{nil, {0}, {0, 0, 0}, {0, 0, 0, 1, 2}} {
		if _, err := ParsePrivImageResult(bad); err == nil {
			t.Fatalf("accepted image result length %d", len(bad))
		}
	}
}
