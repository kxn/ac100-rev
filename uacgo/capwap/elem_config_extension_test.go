package capwap

import (
	"bytes"
	"testing"
)

func TestPrivConfigExtensionRoundtrip(t *testing.T) {
	for _, payload := range [][]byte{nil, {0xaa}, {1, 2, 3, 4}} {
		want := PrivConfigExtension{Version: 2, Payload: payload}
		got, err := ParsePrivConfigExtension(want.AssembleValue())
		if err != nil || got.Version != want.Version || !bytes.Equal(got.Payload, payload) {
			t.Fatalf("roundtrip %x: %+v %v", payload, got, err)
		}
	}
	for _, bad := range [][]byte{{}, {0, 0, 0, 0}, {0, 0, 0, 0, 2, 1}, {0, 0, 0, 0, 0, 2}} {
		if _, err := ParsePrivConfigExtension(bad); err == nil {
			t.Fatalf("malformed %x accepted", bad)
		}
	}
}
