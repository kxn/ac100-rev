package admin

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"uacgo/cweng"
)

func TestV4RFChannelValidatorMatchesOriginalWithoutNormalizingBandwidth(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-rf-channel-validation-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Rows []struct {
			Region             uint8
			Channel, Bandwidth int
			RowsPresent        bool `json:"rows_present"`
			RRST               bool
			Result             uint32
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil || len(data.Rows) != 56 {
		t.Fatal("missing original channel validator evidence", err)
	}
	for _, row := range data.Rows {
		if !row.RRST {
			continue // The non-RRST mutex/UI branch is not this helper.
		}
		ap := cweng.APStatus{RadioLinkage: &cweng.RadioLinkage{Rows: []cweng.RadioLinkageRow{{TableMask: 1, Regions: []int{7}, Radios: []cweng.RadioLinkageMember{{Radio: 1, Channels: []int{36}, Bandwidths: []int{0}}}}}}}
		if !row.RowsPresent {
			ap.RadioLinkage.Rows = nil
		}
		ch := max(0, row.Channel)
		r := RadioSetting{Radio: 1, Channel: &ch, Advanced: &RadioAdvanced{Bandwidth: row.Bandwidth}}
		setNativeRFChannel(&r, row.Channel)
		before := cloneRadio(r)
		err := validateV4RRSTChannel(r, ap, row.Region)
		if (err == nil) != (row.Result == 1) || !reflect.DeepEqual(r, before) {
			t.Fatal("RRST validation normalized an input or differs from native comparison", row, err, r)
		}
	}
}

func TestV4RFHTTPRejectsRRSTChannelAndPreservesAcceptedWidth(t *testing.T) {
	m, ap, r := regionRFEditorFixture(t)
	ap.RadioLinkage = &cweng.RadioLinkage{DefaultBandwidths: cweng.NumberList{0}, DefaultChannels: cweng.NumberList{149}, Rows: []cweng.RadioLinkageRow{{TableMask: 1, Regions: []int{3}, Radios: []cweng.RadioLinkageMember{{Radio: 1, Channels: []int{36}, Bandwidths: []int{0}}}}}}
	m.mu.Lock()
	m.known[ap.ID] = ap
	version := m.config.Version
	m.mu.Unlock()
	ch := 149 // In the model's ordinary channel list, outside current RRST.
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: ap.ID, Radio: 1, Channel: &ch})
	if w.Code != 400 || m.config.Version != version || nativeRFChannel(m.config.Radios[0]) != 36 {
		t.Fatal("invalid channel was normalized/committed instead of rejected", w.Code, w.Body.String())
	}
	a := *r.Advanced
	a.Beacon++
	ch = 36
	w = callManagement(t, m, "POST", "radios", RadioSetting{AP: ap.ID, Radio: 1, Channel: &ch, Advanced: &a})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := m.config.Radios[0]
	if nativeRFChannel(got) != 36 || got.Advanced.Bandwidth != 3 {
		t.Fatal("validator's BW output or V6 control defaults replaced explicit RF input", got)
	}
}

func TestV4InheritedRFDoesNotUseV6TableZeroNormalizer(t *testing.T) {
	ap := linkedAPFixture()
	ch := 48
	a := defaultRadioAdvanced(ap.Capabilities[0])
	a.Bandwidth = 3
	p := defaultMobility()
	p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
	cfg := Config{Mobility: &p, Groups: []APGroup{{ID: "g", Name: "G", Options: APOptions{Radios: []RadioSetting{{Radio: 1, Channel: &ch, Advanced: &a}}}}}, APProfiles: []APProfile{{AP: ap.ID, Group: "g"}}}
	got := effectiveRadioConfig(cfg, ap).Radios[0]
	if *got.Channel != 48 || got.Advanced.Bandwidth != 3 {
		t.Fatal("V4 inheritance ran another version's normalizer", got)
	}
}

func TestV4Channel165RequiresHigh5GBand(t *testing.T) {
	ch := 165
	low := cweng.RadioCapability{RadioID: 2, Band: "5 GHz", Channels: []int{36, 40, 44, 48}, Bandwidths: []int{0, 1, 2, 3}, Modes: []int{6, 7, 10, 11}, MaxClients: 128}
	lowAdv := defaultRadioAdvanced(low)
	lowAdv.Mode = 11
	lowAdv.Bandwidth = 0
	r := RadioSetting{Radio: 2, Channel: &ch, Advanced: &lowAdv}
	if validateAdvanced(r, cweng.APStatus{}, low) == nil {
		t.Fatal("low-5G-only radio accepted channel 165")
	}

	high := cweng.RadioCapability{RadioID: 2, Band: "5 GHz", Channels: []int{149, 153, 157, 161, 165}, Bandwidths: []int{0, 1, 2, 3}, Modes: []int{6, 7, 10, 11}, MaxClients: 128}
	highAdv := defaultRadioAdvanced(high)
	highAdv.Mode = 11
	highAdv.Bandwidth = 0
	r = RadioSetting{Radio: 2, Channel: &ch, Advanced: &highAdv}
	if err := validateAdvanced(r, cweng.APStatus{}, high); err != nil {
		t.Fatalf("high-5G radio 20 MHz channel 165 rejected: %v", err)
	}
	highAdv.Bandwidth = 1
	if validateAdvanced(r, cweng.APStatus{}, high) == nil {
		t.Fatal("high-5G radio non-20 MHz channel 165 accepted")
	}
}

func TestV4RRMRejectsChannel165ForLow5GRadioBeforeModeFallback(t *testing.T) {
	cap := cweng.RadioCapability{RadioID: 1, Band: "5 GHz", Channels: []int{36, 40, 44, 48}, Bandwidths: []int{0, 1, 2, 3}, Modes: []int{6, 7, 10, 11}, MaxClients: 128}
	previous := 36
	r := RadioSetting{Radio: 1, Channel: &previous, Advanced: &RadioAdvanced{Mode: 11, Bandwidth: 0}}
	ap := cweng.APStatus{ID: "a", EntryID: 1, RadioLinkage: &cweng.RadioLinkage{DefaultChannels: cweng.NumberList{36}, DefaultBandwidths: cweng.NumberList{0}, Rows: []cweng.RadioLinkageRow{{TableMask: 1, Regions: []int{7}, Radios: []cweng.RadioLinkageMember{{Radio: 1, Channels: []int{36}, Bandwidths: []int{0}}}}}}}
	cfg := Config{APRegionDB: map[string]APRegionRecord{"a": {EntryID: 1, Region: 7}}}
	got := mergeV4RRMRadio(r, cap, ap, cfg, 165, 0, true, false)
	if nativeRFChannel(got) != 36 {
		t.Fatalf("low-5G RRM radio accepted channel 165: %d", nativeRFChannel(got))
	}
}
