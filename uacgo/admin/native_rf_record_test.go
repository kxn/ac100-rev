package admin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
	"uacgo/cweng"
)

func TestNativeRFModelResetRecordAndDigestMatchOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/rf-record-projection-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Band, AC, AX, BE, Enabled, Width, HDAP int
			Before, After, Rates, MD5              string
		} `json:"common"`
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 384 {
		t.Fatal("missing native common reset/MD5 cases", err)
	}
	for _, row := range evidence.Rows {
		before, err := hex.DecodeString(row.Before)
		if err != nil || len(before) != 84 {
			t.Fatal("bad native before record", row)
		}
		after, err := hex.DecodeString(row.After)
		if err != nil || len(after) != 84 {
			t.Fatal("bad native after record", row)
		}
		source := NativeRFState{Known: nativeRFAllKnown, Raw: [50]byte(before[8:58])}
		old := RadioAdvanced{RSSIRestrict: before[43] == 1, RSSIThreshold: int(int8(before[44])), RSSIKick: before[45] == 1, RSSIKickThreshold: int(int8(before[46]))}
		c := cweng.RadioCapability{RadioID: 1, Band: []string{"2.4 GHz", "5 GHz"}[row.Band], MaxClients: 64, Modes: []int{6, 7, 9, 10, 11, 12, 13}, Bandwidths: []int{0, 1, 2}, Channels: []int{1, 6, 11, 149}, SupportAC: row.AC != 0, SupportAX: row.AX != 0, SupportBE: row.BE != 0, DefaultBandwidth: &row.Width}
		ap := cweng.APStatus{ID: "native", EntryID: 1, HDAPModel: row.HDAP != 0}
		r := modelResetRadio(ap, c, row.Enabled != 0, RadioSetting{NativeRF: &source, Advanced: &old})
		projected, err := nativeRFChecksumRadio(r, ap, c)
		if err != nil || !bytes.Equal(projected.Entry[8:58], after[8:58]) || projected.Entry[72] != after[72] {
			t.Fatal("native model reset bytes differ", row, hex.EncodeToString(projected.Entry[8:58]), err)
		}
		if source.Raw != [50]byte(before[8:58]) {
			t.Fatal("reset mutated the source record")
		}
		rates, err := hex.DecodeString(row.Rates)
		if err != nil || len(rates) != 72 {
			t.Fatal("bad native rate fixture")
		}
		db := cweng.V4ChecksumDatabase{Radios: []cweng.V4ChecksumRadio{projected}, Rates: [72]byte(rates)}
		got := db.Checksum()
		if hex.EncodeToString(got[:]) != row.MD5 {
			t.Fatal("typed RF projection digest differs from original callback/MD5", row)
		}
	}
}

func TestNativeRFProjectionRejectsUnknownPaddingAndAbsolutePower(t *testing.T) {
	c := axCapabilities(63)[0]
	ap := cweng.APStatus{ID: "legacy", EntryID: 1}
	r := modelResetRadio(ap, c, true, RadioSetting{Advanced: &RadioAdvanced{RSSIThreshold: -70, RSSIKickThreshold: -85}})
	if _, err := nativeRFChecksumRadio(r, ap, c); err == nil {
		t.Fatal("legacy config invented native padding")
	}
	if r.NativeRF == nil || r.NativeRF.has(11, 1) || r.NativeRF.has(15, 1) || r.NativeRF.has(29, 1) {
		t.Fatal("reset incorrectly declared preserved padding known")
	}
	// Public auto0 must not silently reuse an obsolete positive source,
	// even if all padding bytes are present.
	for _, stale := range []int{36, 0} {
		r.NativeRF = &NativeRFState{Known: nativeRFAllKnown}
		r.NativeRF.put16(12, stale)
		if stale == 0 {
			r.NativeRF.Known &^= uint64(3) << 4
		}
		if _, err := nativeRFChecksumRadio(r, ap, c); err == nil {
			t.Fatal("unknown automatic channel was invented", stale)
		}
	}
	r.NativeRF = &NativeRFState{Known: nativeRFAllKnown}
	power := 12
	r.Power, r.PowerLevel = &power, nil
	if _, err := nativeRFChecksumRadio(r, ap, c); err == nil {
		t.Fatal("absolute dBm silently became a native power-level byte")
	}
}

func TestNativeRFMeshChannelSurvivesFollowingFreezeAndRestart(t *testing.T) {
	for _, native := range []int{0, -1} {
		cfg, child := meshStateFixture()
		zero := 0
		cfg.Radios[0].Channel = &zero
		setNativeRFChannel(&cfg.Radios[0], native)
		before := meshStateRadio(t, cfg, child, 1)
		if got, known := retainedNativeRFChannel(before); !known || got != native {
			t.Fatal("following CAP lost its native auto source", native, got, known)
		}
		// Both an intentional backhaul-mode change and an asynchronous CAP
		// loss must freeze the native channel, not just the public auto0.
		next := cfg
		mode := *cfg.Mesh
		mode.BackhaulMode = 1
		next.Mesh = &mode
		next = retainMeshRadioState(cfg, next, cfg.meshInventory)
		if err := validateMeshRadioState(next.MeshRadioState); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		var restored Config
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}
		restored.meshInventory = cfg.meshInventory
		if got := nativeRFChannel(meshStateRadio(t, restored, child, 1)); got != native {
			t.Fatal("mode change/restart lost native auto channel", native, got)
		}
		m, _ := testController(t)
		m.config, m.known = cfg, cfg.meshInventory
		m.queueMeshRFFreezeLocked(child)
		frozen := false
		for _, state := range m.meshRFFreeze[child.ID] {
			if state.Radio == 1 {
				frozen = state.NativeChannel != nil && *state.NativeChannel == native
			}
		}
		if !frozen {
			t.Fatal("CAP-loss callback discarded native channel", native)
		}
		orphan := child
		orphan.MeshOrphan = true
		if got := nativeRFChannel(meshStateRadio(t, m.config, orphan, 1)); got != native {
			t.Fatal("held CAP-loss facts lost native source", native, got)
		}
	}
}

func TestNativeRFMeshUnknownHistoryAndExplicitAutoEdit(t *testing.T) {
	cfg, child := meshStateFixture()
	zero := 0
	cfg.Radios[0].Channel = &zero // Legacy parent: unknown native0/-1.
	cfg.Radios[1].NativeRF = &NativeRFState{Known: nativeRFAllKnown}
	if r := meshStateRadio(t, cfg, child, 1); r.NativeRF == nil || r.NativeRF.has(12, 2) {
		t.Fatal("Mesh following guessed the legacy parent's native auto value", r)
	}
	// An older persisted frozen auto row also cannot borrow the child's
	// unrelated source0. Positive frozen channels remain unambiguous.
	r := cfg.Radios[1]
	state := MeshRadioState{AP: child.ID, Radio: 1, Baseline: meshRadioBaseline(r), Channel: &zero}
	if got := retainedMeshRadio([]MeshRadioState{state}, r, child); got.NativeRF.has(12, 2) {
		t.Fatal("old frozen auto claimed source bytes it did not store")
	}
	positive := 11
	state.Channel = &positive
	if got := retainedMeshRadio([]MeshRadioState{state}, r, child); nativeRFChannel(got) != 11 || !got.NativeRF.has(12, 2) {
		t.Fatal("positive frozen channel lost its unambiguous value")
	}
	// Public0 -> public0 can still be an explicit native0 -> -1 edit.
	r.Channel = &zero
	setNativeRFChannel(&r, 0)
	state.Channel, state.NativeChannel, state.Baseline = &zero, &zero, meshRadioBaseline(r)
	setNativeRFChannel(&r, -1)
	if got := retainedMeshRadio([]MeshRadioState{state}, r, child); nativeRFChannel(got) != -1 {
		t.Fatal("frozen overlay masked an explicit auto edit")
	}
	bad := -2
	state.NativeChannel = &bad
	if err := validateMeshRadioState([]MeshRadioState{state}); err == nil {
		t.Fatal("invalid native channel was accepted")
	}
}

func TestNativeRFChannelSourceChangesHDAPBranchAndSurvivesJSON(t *testing.T) {
	b, err := os.ReadFile("../../docs/rf-record-projection-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Source  int `json:"channel"`
			Inherit int `json:"flag"`
			Peer    int `json:"peer_channel"`
		} `json:"peer"`
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 4 {
		t.Fatal("missing native channel0/-1 cases", err)
	}
	matched := 0
	for _, row := range evidence.Rows {
		if row.Inherit != 65535 {
			continue
		} // hdapRelatedRadio implements the inheritance call's -1 flag.
		channel := 0
		source := RadioSetting{Radio: 1, Channel: &channel}
		setNativeRFChannel(&source, row.Source)
		b, _ := json.Marshal(source)
		var restored RadioSetting
		if err := json.Unmarshal(b, &restored); err != nil {
			t.Fatal(err)
		}
		peer := hdapRelatedRadio(restored, RadioSetting{Radio: 1})
		want := row.Peer
		if want == 65535 {
			want = 0
		}
		if peer.Channel == nil || *peer.Channel != want {
			t.Fatal("native channel provenance was lost", row, peer)
		}
		if got := nativeRFChannel(peer); got != row.Peer && !(got == -1 && row.Peer == 65535) {
			t.Fatal("peer metadata kept the wrong native channel", got, row)
		}
		matched++
	}
	if matched != 2 {
		t.Fatal("wrong native inheritance scope", matched)
	}
}

func TestNativeRFManualEditorStillValidatesUnsupportedRSSI(t *testing.T) {
	m, _, ap := axManagerFixture(t)
	a := defaultRadioAdvanced(ap.Capabilities[0])
	a.RSSIRestrict, a.RSSIThreshold = true, -70
	r := RadioSetting{AP: ap.ID, Radio: 1, NativeRF: &NativeRFState{Known: nativeRFAllKnown}, Advanced: &a}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	m.saveRadioHTTP(w, httptest.NewRequest("POST", "/api/radios", bytes.NewReader(b)))
	if w.Code != 400 {
		t.Fatal("retained metadata authorized a new unsupported RSSI setting", w.Code, w.Body.String())
	}
}

func TestNativeRFExplicitAutoEditReplacesRestoredChannelZero(t *testing.T) {
	m, _, ap := axManagerFixture(t)
	zero := 0
	r := RadioSetting{AP: ap.ID, Radio: 1, Channel: &zero, NativeRF: &NativeRFState{Known: nativeRFAllKnown}, Advanced: m.config.Radios[0].Advanced}
	m.config.Radios = []RadioSetting{r}
	if nativeRFChannel(r) != 0 {
		t.Fatal("bad native0 input")
	}
	body := RadioSetting{AP: ap.ID, Radio: 1, Channel: &zero}
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	m.saveRadioHTTP(w, httptest.NewRequest("POST", "/api/radios", bytes.NewReader(b)))
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if nativeRFChannel(m.config.Radios[0]) != -1 || nativeRFChannel(r) != 0 {
		t.Fatal("explicit auto failed to replace native0 independently of its source")
	}
}

func TestNativeRFModelJoinRetainsRSSIThroughLostAndGainedCapabilities(t *testing.T) {
	for _, support := range []bool{false, true} {
		m, _, child, _ := refreshFixture(t)
		old := m.known[child]
		old.GeneralCapabilities = nil // Old wire view hid the stored preference.
		m.known[child] = old
		a := defaultRadioAdvanced(old.Capabilities[0])
		a.RSSIRestrict, a.RSSIKick, a.RSSIThreshold, a.RSSIKickThreshold = true, true, -73, -86
		m.config.APProfiles = []APProfile{{AP: child, Options: APOptions{Radios: []RadioSetting{{Radio: 1, Advanced: &a}}}}}
		ap := old
		ap.ModelID++
		ap.Encapsulated = false
		if support {
			ap.GeneralCapabilities = []uint32{1 << 1}
		}
		if err := m.registerAPJoin(ap, false); err != nil {
			t.Fatal("retained RSSI state blocked native model reset", support, err)
		}
		var found *RadioAdvanced
		for _, r := range m.config.Radios {
			if r.AP == child && r.Radio == 1 {
				found = r.Advanced
			}
		}
		if found == nil || !found.RSSIRestrict || !found.RSSIKick || found.RSSIThreshold != -73 || found.RSSIKickThreshold != -86 {
			t.Fatal("model Join erased stored RSSI state", support, found)
		}
	}
}

func TestNativeRFModelResetUsesLatestRSSIEditNotOldSourceBytes(t *testing.T) {
	c := axCapabilities(63)[0]
	a := defaultRadioAdvanced(c)
	a.RSSIRestrict, a.RSSIKick, a.RSSIThreshold, a.RSSIKickThreshold = true, true, -68, -81
	previous := RadioSetting{NativeRF: &NativeRFState{Known: nativeRFAllKnown}, Advanced: &a}
	r := modelResetRadio(cweng.APStatus{ID: "edit"}, c, true, previous)
	if !r.Advanced.RSSIRestrict || !r.Advanced.RSSIKick || r.Advanced.RSSIThreshold != -68 || r.Advanced.RSSIKickThreshold != -81 {
		t.Fatal("reset reused obsolete import bytes")
	}
}
