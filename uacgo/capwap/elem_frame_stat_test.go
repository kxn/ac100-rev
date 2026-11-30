package capwap

import (
	"bytes"
	"testing"
)

func TestPrivFrameStatRoundtrip(t *testing.T) {
	in := PrivFrameStat{Radio: 2, Reserved: [3]byte{1, 2, 3}}
	for i := range in.Counters {
		in.Counters[i] = uint32(i) * 7
	}
	wire := in.AssembleValue()
	if len(wire) != privFrameStatLen {
		t.Fatalf("wire len = %d", len(wire))
	}
	out, err := ParsePrivFrameStat(wire)
	if err != nil || out.Radio != 2 || out.Counters[29] != 203 {
		t.Fatal(out, err)
	}
	if !bytes.Equal(out.AssembleValue(), wire) {
		t.Fatal("roundtrip changed wire")
	}
	for _, bad := range [][]byte{wire[:len(wire)-1], append(append([]byte{}, wire...), 0), append([]byte{0x20}, wire[1:]...)} {
		if _, err := ParsePrivFrameStat(bad); err == nil {
			t.Fatal("malformed frame stat accepted")
		}
	}
}
