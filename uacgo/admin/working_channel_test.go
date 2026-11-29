package admin

import (
	"encoding/binary"
	"testing"

	"uacgo/cweng"
)

func TestWorkingChannelValueMatchesFirmwareBitmap(t *testing.T) {
	aps := []cweng.APStatus{
		{Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}, {Radio: 2, Channel: 40}}},
		{Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}, {Radio: 2, Channel: 149}}},
		{Online: false, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 11}}},
	}
	v := workingChannelValue(aps)
	if v[6>>5]&(1<<(6&31)) == 0 {
		t.Fatalf("channel 6 not set: %v", v)
	}
	if v[40>>5]&(1<<(40&31)) == 0 {
		t.Fatalf("channel 40 not set: %v", v)
	}
	if v[149>>5]&(1<<(149&31)) == 0 {
		t.Fatalf("channel 149 not set: %v", v)
	}
	if v[11>>5]&(1<<(11&31)) == 0 {
		t.Fatalf("configured channel 11 of an offline AP must stay set: %v", v)
	}
	wire := v.AssembleValue()
	if len(wire) != 24 {
		t.Fatalf("wire length = %d, want 24", len(wire))
	}
	if got := binary.BigEndian.Uint32(wire[0:]); got != v[0] {
		t.Fatalf("first word = %#x, want %#x", got, v[0])
	}
}
