package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestCAPRadioEnableMatchesOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/cap-radio-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	// Decode names explicitly, retaining the native scenario shape.
	var raw struct {
		Rows []struct {
			Parent        []int   `json:"parent_bands"`
			ParentEnabled []int   `json:"parent_enabled"`
			Target        []int   `json:"target_bands"`
			TargetEnabled []int   `json:"target_enabled"`
			CAP           int     `json:"cap"`
			FailAt        int     `json:"fail_at"`
			Setters       [][]int `json:"setters"`
		} `json:"cap_changes"`
	}
	if err = json.Unmarshal(b, &raw); err != nil || len(raw.Rows) != 540 {
		t.Fatal("original CAP enable cases missing", err)
	}
	for _, row := range raw.Rows {
		if row.CAP == -1 {
			continue // CAP-clear preservation is covered through the real state writer below.
		}
		var ap, parent cweng.APStatus
		enabled := map[uint8]bool{}
		want := map[uint8]bool{}
		for i, band := range row.Parent {
			parent.Capabilities = append(parent.Capabilities, cweng.RadioCapability{RadioID: uint8(i + 1), Band: modelTestBand(band)})
			enabled[uint8(i+1)] = row.ParentEnabled[i] == 1
		}
		for i, band := range row.Target {
			ap.Capabilities = append(ap.Capabilities, cweng.RadioCapability{RadioID: uint8(i + 1), Band: modelTestBand(band)})
			want[uint8(i+1)] = row.TargetEnabled[i] == 1
		}
		for _, call := range row.Setters {
			if call[2] != 0 {
				t.Fatal("native CAP listener sent instead of updating DB", call)
			}
			want[uint8(call[0]&15)] = call[1] != 0
		}
		got := capRadioStates(ap, parent, enabled)
		for _, c := range ap.Capabilities {
			if row.FailAt != 0 && int(c.RadioID) >= row.FailAt {
				break
			}
			if got[c.RadioID] != want[c.RadioID] {
				t.Fatal(row, got, want)
			}
		}
	}
}

func capRadioManager(t *testing.T) (*Manager, cweng.APStatus, cweng.APStatus) {
	t.Helper()
	m, _ := meshRestoreManager(t, t.TempDir())
	cfg, child := meshStateFixture()
	root := cfg.meshInventory[child.MeshParent]
	off := false
	cfg.Radios[0].Enabled = &off
	a := defaultRadioAdvanced(root.Capabilities[0])
	a.MaxClients = 64
	cfg.Radios[0].Advanced = &a
	root.ConnectedAt, child.ConnectedAt = time.Now(), time.Now()
	m.known[root.ID], m.known[child.ID] = root, child
	cfg.meshInventory = m.known
	m.config = cfg
	return m, root, child
}

func TestCAPRadioEnableUsesDirectCAPAndMissingBandDefaultsOn(t *testing.T) {
	m, root, child := capRadioManager(t)
	parent := meshRadioPeer("02:00:00:00:00:31", 2)
	parent.MeshDevice, parent.MeshParent = true, root.ID
	parent.Capabilities = parent.Capabilities[1:] // direct CAP has no low-band radio
	parent.Capabilities[0].RadioID = 1
	parent.Radios = 1
	m.known[parent.ID] = parent
	child.MeshParent = parent.ID
	m.known[child.ID] = child
	r := meshStateRadio(t, m.config, child, 1)
	if r.Enabled == nil || !*r.Enabled {
		t.Fatal("enable followed the remote root instead of the direct-CAP ON fallback", r)
	}
}

func TestCAPRadioClearPreservesRFThroughRestartAndResumesAtJoin(t *testing.T) {
	m, root, child := capRadioManager(t)
	before := meshStateRadio(t, m.config, child, 1)
	current := child
	current.MeshParent = ""
	m.observeAPState(current)
	after := meshStateRadio(t, m.config, current, 1)
	if *after.Channel != *before.Channel || *after.Enabled != *before.Enabled || *after.PowerLevel != *before.PowerLevel || after.Advanced.MaxClients != before.Advanced.MaxClients {
		t.Fatal("CAP clear reset the retained RF database", before, after)
	}
	restarted, _ := meshRestoreManager(t, filepath.Dir(m.path))
	if r := meshStateRadio(t, restarted.config, current, 1); *r.Channel != *before.Channel || *r.Enabled || r.Advanced.MaxClients != 64 {
		t.Fatal("retained CAP RF state did not survive restart", r)
	}
	channel, level, on := 11, 7, true
	m.config.Radios[0].Channel, m.config.Radios[0].PowerLevel, m.config.Radios[0].Enabled = &channel, &level, &on
	current.MeshParent, current.ConnectedAt = root.ID, child.ConnectedAt.Add(time.Second)
	if err := m.registerAPJoin(current, false); err != nil {
		t.Fatal(err)
	}
	r := meshStateRadio(t, m.config, current, 1)
	if *r.Channel != 11 || !*r.Enabled || *r.PowerLevel != 7 || meshRadioDetached(m.config, current) {
		t.Fatal("fresh Join did not resume current CAP RF copying", r)
	}
}

func TestCAPRadioRootMoveFreezesBeforeNewFactsAndRetriesFailedSave(t *testing.T) {
	m, root, child := capRadioManager(t)
	before := meshStateRadio(t, m.config, child, 1)
	owner := meshRadioPeer("02:00:00:00:00:41", 2)
	owner.MeshDevice = true
	m.known[owner.ID] = owner
	ch := 11
	m.config.Radios = append(m.config.Radios, RadioSetting{AP: owner.ID, Radio: 1, Channel: &ch})
	current := root
	current.MeshParent = owner.ID
	generation := m.masterPolicyGenerations[child.ID]
	path := m.path
	m.path = t.TempDir()
	m.observeAPState(current)
	if m.masterPolicyGenerations[child.ID] == generation {
		t.Fatal("in-flight child policy retained its pre-detach generation")
	}
	if len(m.config.MeshRadioState) != 0 || len(m.meshRFFreeze[child.ID]) == 0 {
		t.Fatal("failed save published state or lost the accepted detach event")
	}
	if r := meshStateRadio(t, m.config, child, 1); *r.Channel != *before.Channel || *r.Enabled != *before.Enabled {
		t.Fatal("old child followed the moving CAP while its freeze write was retrying", r)
	}
	m.path = path
	m.mu.Lock()
	m.mergeAPSnapshotLocked(nil, m.apStateSnapshotLocked())
	m.mu.Unlock()
	if len(m.config.MeshRadioState) != 2 || len(m.meshRFFreeze) != 0 || len(m.config.meshRFHold) != 0 {
		t.Fatal("accepted freeze was not retried without another ownership change")
	}
	orphan := child
	orphan.MeshOrphan = true
	m.observeAPState(orphan)
	if r := meshStateRadio(t, m.config, orphan, 1); *r.Channel != *before.Channel || *r.Enabled != *before.Enabled {
		t.Fatal("later orphan callback overwrote the pre-move RF snapshot", r)
	}
}

func TestCAPRadioFreezeRejectsStaleSnapshotsAndExplicitEditsTakePrecedence(t *testing.T) {
	m, _, child := capRadioManager(t)
	changed := child
	changed.MeshOrphan = true
	m.mu.Lock()
	stale := m.apStateSnapshotLocked()
	m.nextAPStateRevisionLocked(child.ID)
	m.mergeAPSnapshotLocked([]cweng.APStatus{changed}, stale)
	m.mu.Unlock()
	if len(m.config.MeshRadioState) != 0 || len(m.meshRFFreeze) != 0 {
		t.Fatal("rejected snapshot froze RF state")
	}
	m.observeAPState(changed)
	on, channel := true, 11
	m.config.Radios[1].Enabled, m.config.Radios[1].Channel = &on, &channel
	r := meshStateRadio(t, m.config, changed, 1)
	if !*r.Enabled || *r.Channel != 11 {
		t.Fatal("retained state hid an explicit detached-node RF edit", r)
	}
	if err := validateMeshRadioState(m.config.MeshRadioState); err != nil {
		t.Fatal(err)
	}
	// Older retained records keep their old baseline format and no enable/client overlay.
	old, legacyChild := meshStateFixture()
	next := old
	policy := *old.Mesh
	policy.BackhaulMode = 1
	next.Mesh = &policy
	next = retainMeshRadioState(old, next, old.meshInventory)
	if len(next.MeshRadioState) == 0 || next.MeshRadioState[0].CommonBaseline != "" {
		t.Fatal("legacy retention was rewritten")
	}
	if got := meshStateRadio(t, next, legacyChild, 1); *got.Channel != 6 {
		t.Fatal("legacy RF restore changed", got)
	}
}

func TestCAPRadioFailedRestoreRetainsFactsSuccessfulRestoreClearsThem(t *testing.T) {
	m, root, _ := capRadioManager(t)
	current := root
	current.MeshParent = "unknown-owner"
	path := m.path
	m.path = t.TempDir()
	m.observeAPState(current)
	if len(m.meshRFFreeze) == 0 {
		t.Fatal("missing pending freeze fixture")
	}
	m.mu.Lock()
	if err := m.restoreConfigurationLocked(m.config, nil); err == nil || len(m.config.meshRFHold) == 0 {
		m.mu.Unlock()
		t.Fatal("failed restore discarded accepted facts")
	}
	m.path = path
	if err := m.restoreConfigurationLocked(m.config, nil); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	if len(m.meshRFFreeze) != 0 || len(m.config.meshRFHold) != 0 {
		m.mu.Unlock()
		t.Fatal("old facts survived explicit restoration")
	}
	m.mu.Unlock()
}
