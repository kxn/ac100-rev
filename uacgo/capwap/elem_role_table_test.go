package capwap

import (
	"bytes"
	"testing"
)

func TestPrivRadioRoleTableRoundtrip(t *testing.T) {
	for _, want := range []PrivRadioRoleTable{
		{Role: 0},
		{Role: 1},
		{Role: 1, Data: []byte{1, 2, 3}},
	} {
		got, err := ParsePrivRadioRoleTable(want.AssembleValue())
		if err != nil || !bytes.Equal(got.AssembleValue(), want.AssembleValue()) {
			t.Fatalf("role table %+v: %v %+v", want, err, got)
		}
	}
	for _, bad := range [][]byte{{}, {0, 1}} {
		if _, err := ParsePrivRadioRoleTable(bad); err == nil {
			t.Fatalf("accepted malformed role table %x", bad)
		}
	}
}
