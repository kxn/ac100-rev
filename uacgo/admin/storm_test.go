package admin

import (
	"encoding/binary"
	"testing"

	"uacgo/cweng"
)

func stormAP() cweng.APStatus {
	return cweng.APStatus{
		GeneralCapabilities: []uint32{1 << 14},
		SubCapabilities:     map[uint16]uint32{14: 1 | 8},
	}
}

func TestStormLeavesProxyDefaultWhenUnconfigured(t *testing.T) {
	els, err := stormElements(StormConfig{Rate: 1024}, stormAP())
	if err != nil {
		t.Fatal(err)
	}
	if len(els) != 1 || binary.BigEndian.Uint16(els[0].Value[6:8]) != 0x46 {
		t.Fatalf("unconfigured proxy must send 0x46 only, got %#v", els)
	}
}

func TestStormSendsProxyWhenConfigured(t *testing.T) {
	cfg := StormConfig{Rate: 1024}
	cfg.ARP = ProxyPolicy{Enabled: true, Scope: 3}
	els, err := stormElements(cfg, stormAP())
	if err != nil {
		t.Fatal(err)
	}
	if len(els) != 2 || binary.BigEndian.Uint16(els[1].Value[6:8]) != 0xcb {
		t.Fatalf("configured proxy must add 0xcb, got %#v", els)
	}
}
