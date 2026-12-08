package admin

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"uacgo/cweng"
	firmware "uacgo/rrm"
)

func TestV4RRMChannelAndBandwidthMergeMatchesOriginalSetter(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-rrm-channel-merge-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Rows []struct {
			Channel           int
			ChannelApply      bool `json:"channel_apply"`
			Bandwidth         int
			BWApply           bool `json:"bw_apply"`
			SupportAC         bool `json:"support_ac"`
			PreviousBandwidth int  `json:"previous_bandwidth"`
			Mode              int
			After             string
			Fault             string
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil || len(data.Rows) != 109 {
		t.Fatal("missing native RRM merge evidence", err, len(data.Rows))
	}
	ap := cweng.APStatus{ID: "rrm", EntryID: 1, RadioLinkage: &cweng.RadioLinkage{
		DefaultBandwidths: cweng.NumberList{0}, DefaultChannels: cweng.NumberList{149},
		Rows: []cweng.RadioLinkageRow{{TableMask: 1, Regions: []int{7}, Radios: []cweng.RadioLinkageMember{{Radio: 1, Channels: []int{36}, Bandwidths: []int{0}}}}},
	}}
	cfg := Config{APRegionDB: map[string]APRegionRecord{ap.ID: {EntryID: ap.EntryID, Region: 7}}}
	for _, row := range data.Rows {
		cap := cweng.RadioCapability{RadioID: 1, Band: "5 GHz", SupportAC: row.SupportAC}
		ch := 36
		r := RadioSetting{AP: ap.ID, Radio: 1, Channel: &ch, Advanced: &RadioAdvanced{Mode: row.Mode, Bandwidth: row.PreviousBandwidth}}
		before := cloneRadio(r)
		got := mergeV4RRMRadio(r, cap, ap, cfg, row.Channel, row.Bandwidth, row.ChannelApply, row.BWApply)
		b, err := hex.DecodeString(row.After)
		if err != nil || len(b) != 84 {
			t.Fatal("invalid native RF record", err)
		}
		wantCh := int(int16(uint16(b[12])<<8 | uint16(b[13])))
		if nativeRFChannel(got) != wantCh || got.Advanced.Mode != int(b[9]) || got.Advanced.Bandwidth != int(b[10]) || !reflect.DeepEqual(r, before) {
			t.Fatal("RRM merge differs from original DB setter or mutates source", row, got, b[9:14])
		}
	}
}

func TestV4RRMPlannerKeepsValidWidthAndPowerAfterChannelFallback(t *testing.T) {
	ap := cweng.APStatus{ID: "rrm", EntryID: 1, RadioLinkage: &cweng.RadioLinkage{
		DefaultBandwidths: cweng.NumberList{0}, DefaultChannels: cweng.NumberList{149},
		Rows: []cweng.RadioLinkageRow{{TableMask: 1, Regions: []int{7}, Radios: []cweng.RadioLinkageMember{{Radio: 1, Channels: []int{36}, Bandwidths: []int{0}}}}},
	}}
	cap := cweng.RadioCapability{RadioID: 1, Band: "5 GHz", SupportAC: true, Channels: []int{36, 149}, Modes: []int{7, 9}, Bandwidths: []int{0, 2, 3}, MinPower: 3, MaxPower: 24, MaxClients: 64}
	ap.Capabilities = []cweng.RadioCapability{cap}
	p := defaultMobility()
	p.ModeSource = v4ModeSource
	a := defaultRadioAdvanced(cap)
	a.Mode, a.Bandwidth = 9, 2
	ch := 36
	cfg := Config{Mobility: &p, APRegionDB: map[string]APRegionRecord{ap.ID: {EntryID: 1, Region: 7}}, Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &ch, Advanced: &a}}}
	for _, candidate := range []uint8{36, 149} {
		run := newRRMRun([]rrmNode{{AP: ap, Cap: cap, BandID: 1, Band: RRMBand{Bandwidth: 3}}})
		run.v4 = &v4RRMRun{channelOK: []bool{true}, powerOK: []bool{true}, powers: []firmware.V4Power{{Current: 15}}}
		run.channels[0], run.levels[0] = candidate, 6
		changes, err := run.changes(v4RRMRule(), cfg)
		if err != nil || len(changes) != 1 {
			t.Fatal(candidate, err, changes)
		}
		got := changes[0]
		if nativeRFChannel(got.Setting) != 36 || got.Bandwidth != 3 || got.Power != 15 || *got.Setting.PowerLevel != 6 {
			t.Fatal("RRM normalized via V6 defaults or dropped BW/power on invalid channel", candidate, got)
		}
	}
}
