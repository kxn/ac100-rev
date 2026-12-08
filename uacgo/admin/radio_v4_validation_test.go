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
	cfg.Mobility = nil
	got = effectiveRadioConfig(cfg, ap).Radios[0]
	if *got.Channel != 36 || got.Advanced.Bandwidth != 0 {
		t.Fatal("V6 inheritance no longer follows its own source defaults", got)
	}
}
