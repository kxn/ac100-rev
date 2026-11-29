package admin

import (
	"encoding/binary"
	"testing"

	"uacgo/capwap"
	"uacgo/cweng"
)

func TestWorkingChannelValueMatchesFirmwareBitmap(t *testing.T) {
	intp := func(v int) *int { return &v }
	aps := []cweng.APStatus{
		{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}, {Radio: 2, Channel: 40}}},
		{ID: "b", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}, {Radio: 2, Channel: 149}}},
		{ID: "c", Online: false, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 11}}},
	}
	cfg := Config{Radios: []RadioSetting{
		{AP: "a", Radio: 1, Channel: intp(6)},
		{AP: "a", Radio: 2, Channel: intp(40)},
		{AP: "b", Radio: 1, Channel: intp(6)},
		{AP: "b", Radio: 2, Channel: intp(149)},
		{AP: "c", Radio: 1, Channel: intp(11)},
	}}
	v := workingChannelValue(aps, cfg)
	for _, ch := range []int{6, 40, 149} {
		if v[ch>>5]&(1<<(ch&31)) == 0 {
			t.Fatalf("channel %d not set: %v", ch, v)
		}
	}
	if v[11>>5]&(1<<(11&31)) != 0 {
		t.Fatalf("offline AP channel 11 must not stay set: %v", v)
	}
	wire := v.AssembleValue()
	if len(wire) != 24 {
		t.Fatalf("wire length = %d, want 24", len(wire))
	}
	if got := binary.BigEndian.Uint32(wire[0:]); got != v[0] {
		t.Fatalf("first word = %#x, want %#x", got, v[0])
	}
}

func TestWorkingChannelValueUsesConfiguredChannelBeforeReport(t *testing.T) {
	intp := func(v int) *int { return &v }
	aps := []cweng.APStatus{{ID: "new", Online: true}}
	cfg := Config{Radios: []RadioSetting{{AP: "new", Radio: 2, Channel: intp(100)}}}
	v := workingChannelValue(aps, cfg)
	if v[100>>5]&(1<<(100&31)) == 0 {
		t.Fatalf("configured channel 100 not set before the first radio report: %v", v)
	}
}

func TestWorkingChannelValueFallsBackToReportedAutoChannel(t *testing.T) {
	zero := 0
	aps := []cweng.APStatus{{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 44}}}}
	v := workingChannelValue(aps, Config{Radios: []RadioSetting{{AP: "a", Radio: 1, Channel: &zero}}})
	if v[44>>5]&(1<<(44&31)) == 0 {
		t.Fatalf("reported auto channel 44 not set: %v", v)
	}
}

func TestWorkingChannelValueSkipsDisabledRadioReport(t *testing.T) {
	disabled := false
	aps := []cweng.APStatus{{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 11}}}}
	cfg := Config{Radios: []RadioSetting{{AP: "a", Radio: 1, Enabled: &disabled}}}
	v := workingChannelValue(aps, cfg)
	if v[11>>5]&(1<<(11&31)) != 0 {
		t.Fatalf("disabled radio channel 11 must not be set: %v", v)
	}
}

func TestWorkingChannelElementsUsePerSSIDForSubCapability(t *testing.T) {
	intp := func(v int) *int { return &v }
	ap := cweng.APStatus{
		ID:                  "ap",
		Online:              true,
		GeneralCapabilities: []uint32{1 << 25},
		SubCapabilities:     map[uint16]uint32{25: 1},
	}
	cfg := Config{
		Radios:   []RadioSetting{{AP: "ap", Radio: 2, Channel: intp(36)}},
		Services: []Service{{ID: "s", WLAN: 1, SSID: "test", Enabled: true, Radios: RadioList{2}}},
	}
	bitmap := workingChannelValue([]cweng.APStatus{ap}, cfg)
	item, els := workingChannelElements(ap, cfg, bitmap)
	if item != "working-channels-by-ssid" || len(els) != 1 {
		t.Fatalf("item=%q elements=%d, want per-SSID 0xc0", item, len(els))
	}
	v := els[0].Value
	if len(v) < 10 || binary.BigEndian.Uint16(v[6:]) != 0xc0 {
		t.Fatalf("element type is not 0xc0: %x", v)
	}
	l := int(binary.BigEndian.Uint16(v[8:]))
	payload := v[10 : 10+l]
	if len(payload) != 5+31 {
		t.Fatalf("payload length = %d, want 36", len(payload))
	}
	if payload[0] != 2 || binary.BigEndian.Uint32(payload[1:5]) != 31 {
		t.Fatalf("payload header = %x", payload[:5])
	}
	rec := payload[5:]
	if rec[0] != 1 || binary.BigEndian.Uint32(rec[1:5]) != 0x1a || rec[5] != 9 || rec[6] != 0x18 {
		t.Fatalf("record = %x", rec[:7])
	}
	if bitmap[36>>5]&(1<<(36&31)) == 0 {
		t.Fatalf("channel 36 missing from bitmap: %v", bitmap)
	}
}

func TestWorkingChannelElementsKeep0x66WithoutSubCapability(t *testing.T) {
	ap := cweng.APStatus{ID: "ap", Online: true, GeneralCapabilities: []uint32{1 << 25}}
	item, els := workingChannelElements(ap, Config{}, capwap.PrivApWorkingChannelList{})
	if item != "working-channels" || len(els) != 1 {
		t.Fatalf("item=%q elements=%d, want 0x66", item, len(els))
	}
	if got := binary.BigEndian.Uint16(els[0].Value[6:]); got != 0x66 {
		t.Fatalf("element type = %#x, want 0x66", got)
	}
}
