package capwap

import (
	"bytes"
	"testing"
)

func TestPrivRetransmitRoundtrip(t *testing.T) {
	p := PrivRetransmit{MaxRetries: 5, Interval: 3, Mode: 1}
	wire := p.AssembleValue()
	if len(wire) != 5 {
		t.Fatalf("wire len = %d, want 5", len(wire))
	}
	got, err := ParsePrivRetransmit(wire)
	if err != nil || got != p {
		t.Fatalf("parse = %+v, %v", got, err)
	}
	for _, bad := range [][]byte{wire[:4], append(append([]byte{}, wire...), 0)} {
		if _, err := ParsePrivRetransmit(bad); err == nil {
			t.Fatalf("accepted bad length %d", len(bad))
		}
	}
	if !bytes.Equal(PrivRetransmit{MaxRetries: 2, Interval: 0x0102, Mode: 3}.AssembleValue(), []byte{2, 0, 1, 2, 3}) {
		t.Fatal("unexpected 0x86 encoding")
	}
}
