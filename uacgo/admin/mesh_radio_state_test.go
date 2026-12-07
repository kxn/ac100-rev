package admin

import (
	"encoding/json"
	"testing"
	"uacgo/cweng"
)

func meshStateFixture() (Config, cweng.APStatus) {
	parent, child := meshRadioPeer("02:00:00:00:00:01", 2), meshRadioPeer("02:00:00:00:00:02", 2)
	parent.MeshDevice, child.MeshDevice = true, true
	child.MeshParent = parent.ID
	parentChannel, childChannel := 6, 1
	parentLevel, childLevel := 3, 10
	cfg := Config{Mesh: meshFixture(), meshInventory: map[string]cweng.APStatus{parent.ID: parent, child.ID: child}, Radios: []RadioSetting{
		{AP: parent.ID, Radio: 1, Channel: &parentChannel, PowerLevel: &parentLevel},
		{AP: child.ID, Radio: 1, Channel: &childChannel, PowerLevel: &childLevel},
	}}
	return cfg, child
}

func meshStateRadio(t *testing.T, cfg Config, ap cweng.APStatus, radio uint8) RadioSetting {
	t.Helper()
	for _, r := range effectiveRadioConfig(cfg, ap).Radios {
		if r.AP == ap.ID && r.Radio == radio {
			return r
		}
	}
	t.Fatal("missing derived radio")
	return RadioSetting{}
}

func TestMeshLeavingDualBackhaulRetainsNativeChildRFState(t *testing.T) {
	old, child := meshStateFixture()
	before := meshStateRadio(t, old, child, 1)
	if *before.Channel != 6 || *before.PowerLevel != 3 {
		t.Fatal("fixture did not inherit dual-backhaul RF", before)
	}
	next := old
	p := *old.Mesh
	p.BackhaulMode = 1
	next.Mesh = &p
	next = retainMeshRadioState(old, next, old.meshInventory)
	after := meshStateRadio(t, next, child, 1)
	if *after.Channel != 6 || *after.PowerLevel != 3 || *old.Radios[1].Channel != 1 {
		t.Fatal("copyFlag0 reverted child RF or mutated the input", before, after)
	}
	if err := validateMeshRadioState(next.MeshRadioState); err != nil {
		t.Fatal(err)
	}
	changedHardware := child
	changedHardware.ModelID++
	if got := meshStateRadio(t, next, changedHardware, 1); *got.Channel != 1 {
		t.Fatal("retained RF crossed hardware identity", got)
	}
	// Persisted/exported controller state must reproduce the result after a
	// restart, without relying on the current AP's telemetry being available.
	raw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	var restored Config
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	restored.meshInventory = old.meshInventory
	got := meshStateRadio(t, restored, child, 1)
	if *got.Channel != 6 || *got.PowerLevel != 3 {
		t.Fatal("restore lost retained RF", got)
	}
}

func TestMeshRetainedRFYieldsToExplicitEditAndRejoinsDualMode(t *testing.T) {
	old, child := meshStateFixture()
	next := old
	p := *old.Mesh
	p.BackhaulMode = 1
	next.Mesh = &p
	next = retainMeshRadioState(old, next, old.meshInventory)
	// A changed independent child input invalidates the retained overlay.
	next.Radios = append([]RadioSetting(nil), next.Radios...)
	channel := 11
	next.Radios[1].Channel = &channel
	if got := meshStateRadio(t, next, child, 1); *got.Channel != 11 {
		t.Fatal("retained snapshot blocked an explicit RF edit", got)
	}
	again := next
	dual := *next.Mesh
	dual.BackhaulMode = 2
	again.Mesh = &dual
	again = retainMeshRadioState(next, again, old.meshInventory)
	if got := meshStateRadio(t, again, child, 1); *got.Channel != 6 {
		t.Fatal("rejoining dual-backhaul did not follow CAP", got)
	}
	last := again
	single := *again.Mesh
	single.BackhaulMode = 1
	last.Mesh = &single
	last = retainMeshRadioState(again, last, old.meshInventory)
	if got := meshStateRadio(t, last, child, 1); *got.Channel != 6 {
		state, _ := json.Marshal(last.MeshRadioState)
		t.Fatalf("second release restored stale independent state: channel=%d states=%s", *got.Channel, state)
	}
}

func TestMeshModeWriterPersistsRetainedRadioState(t *testing.T) {
	m, _ := testController(t)
	old, child := meshStateFixture()
	m.config.Mesh, m.config.Radios = old.Mesh, old.Radios
	m.known = old.meshInventory
	before := meshStateRadio(t, m.snapshot(), child, 1)
	w := callManagement(t, m, "POST", "mesh", map[string]any{
		"enabled": true, "auto_add": true, "ssid": "Backhaul", "backhaul_mode": 1,
	})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	after := meshStateRadio(t, m.snapshot(), child, 1)
	if *before.Channel != *after.Channel || *before.PowerLevel != *after.PowerLevel || len(m.config.MeshRadioState) != 2 {
		t.Fatal("real configuration writer lost native child database state", before, after, m.config.MeshRadioState)
	}
}

func TestMeshV4RFCallbackDoesNotCopyOtherFrequencyBands(t *testing.T) {
	parent, child := meshRadioPeer("cap", 3), meshRadioPeer("re", 3)
	child.MeshParent = parent.ID
	child.Capabilities[2].Band = "6 GHz"
	parentChannel, childChannel := 149, 5
	parentAdvanced, childAdvanced := defaultRadioAdvanced(parent.Capabilities[2]), defaultRadioAdvanced(child.Capabilities[2])
	parentAdvanced.Mode, childAdvanced.Mode = 9, 13
	cfg := Config{Mesh: meshFixture(), meshInventory: map[string]cweng.APStatus{parent.ID: parent}, Radios: []RadioSetting{
		{AP: parent.ID, Radio: 3, Channel: &parentChannel, Advanced: &parentAdvanced},
		{AP: child.ID, Radio: 3, Channel: &childChannel, Advanced: &childAdvanced},
	}}
	got := meshRadioConfig(cfg, child)
	for _, r := range got.Radios {
		if r.AP == child.ID && (*r.Channel != 5 || r.Advanced.Mode != 13) {
			t.Fatal("V4 Mesh copied 5 GHz settings onto a different frequency", r)
		}
	}
}

func TestMeshIndependentBandRetainsRFOnLaterCAPChanges(t *testing.T) {
	old, child := meshStateFixture()
	next := old
	p := *old.Mesh
	p.BackhaulMode = 1
	next.Mesh = &p
	next = retainMeshRadioState(old, next, old.meshInventory)
	next.Radios = append([]RadioSetting(nil), next.Radios...)
	channel, level := 3, 7
	next.Radios[0].Channel, next.Radios[0].PowerLevel = &channel, &level
	got := meshStateRadio(t, next, child, 1)
	if *got.Channel != 6 || *got.PowerLevel != 3 {
		t.Fatal("copyFlag0 band kept following later CAP RF edits", got)
	}
	oldID, target := child.ID, "02:00:00:00:00:03"
	retargetPolicies(&next, oldID, target)
	for _, state := range next.MeshRadioState {
		if state.AP != target {
			t.Fatal("AP replacement left retained RF on the old identity", state)
		}
	}
}
