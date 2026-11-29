package admin

import (
	"encoding/binary"
	"testing"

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
