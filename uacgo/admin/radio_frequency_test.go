package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"uacgo/cweng"
)

func frequencyFixture(t *testing.T) (*Manager, string, cweng.APStatus) {
	t.Helper()
	m, root, _, _ := refreshFixture(t)
	ap := m.known[root]
	alt := ap.Capabilities[1]
	alt.RadioID, alt.MaxSSID = 1, 2
	ap.Capabilities = append([]cweng.RadioCapability{}, ap.Capabilities...)
	ap.Capabilities[0].Alternate = &alt
	m.known[root] = ap
	return m, root, ap
}

func TestRadioFrequencyHTTPResetsCommonAndRebindsBeforeCapacityValidation(t *testing.T) {
	m, root, reported := frequencyFixture(t)
	on, ch, level := true, 11, 3
	a := defaultRadioAdvanced(reported.Capabilities[0])
	a.Beacon, a.DTIM, a.MaxClients = 777, 9, 7
	m.config.Radios = []RadioSetting{{AP: root, Radio: 1, Enabled: &on, Channel: &ch, PowerLevel: &level, Advanced: &a}}
	// Old auto slot3 exceeds the selected band's capacity2. The listener
	// must clear it before validating the new band, without freeing a live slot.
	m.assignments = WLANAssignments{root: {"a": {1: 3, 2: 2}, "b": {1: 1, 2: 1}}}
	freq := 1
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: root, Radio: 1, Frequency: &freq})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	ap := m.known[root]
	r := radioByHDAPTest(t, m.config, ap, 1)
	if ap.Capabilities[0].Band != "5 GHz" || ap.Capabilities[0].MaxSSID != 2 || *r.Channel != 0 || *r.PowerLevel != 10 || r.Advanced.Mode != 9 || r.Advanced.Beacon != 100 || r.Advanced.DTIM != 1 || r.Advanced.MaxClients != 100 {
		t.Fatal("old common fields leaked across the band switch", ap, r)
	}
	if requestedWLAN(m.config.Services[0], root, 1) != 1 || requestedWLAN(m.config.Services[0], root, 2) != 0 || requestedWLAN(m.config.Services[1], root, 1) != 0 || requestedWLAN(m.config.Services[1], root, 2) != 1 {
		t.Fatal("changed-radio ALL/later-radio AUTO cleanup differed", m.config.Services)
	}
	if m.assignments[root]["a"][1] != 3 || m.assignments[root]["b"][1] != 1 {
		t.Fatal("frequency edit released physical reservations before DELETE/commit")
	}
	if reported.Capabilities[0].Band != "2.4 GHz" {
		t.Fatal("advertised capability was mutated")
	}
	before, _ := json.Marshal(m.config.Services)
	// Both the synchronous lifecycle path and inventory polling must keep
	// the controller RD selection, and neither is another RF edit callback.
	m.observeAPState(reported)
	m.mu.Lock()
	m.mergeAPSnapshotLocked([]cweng.APStatus{reported}, m.apStateSnapshotLocked())
	m.mu.Unlock()
	after, _ := json.Marshal(m.config.Services)
	if m.known[root].Capabilities[0].Band != "5 GHz" || string(before) != string(after) {
		t.Fatal("later AP facts reverted the band or replayed the WLAN removal")
	}
	// Going back selects the original retained profile, not a synthetic one.
	freq = 0
	w = callManagement(t, m, "POST", "radios", RadioSetting{AP: root, Radio: 1, Frequency: &freq})
	if w.Code != 202 || m.known[root].Capabilities[0].Band != "2.4 GHz" {
		t.Fatal("return to model band failed", w.Code, w.Body.String())
	}
}

func TestRadioFrequencySameBandAndDisableDoNotReplayWLANCallback(t *testing.T) {
	m, root, _ := frequencyFixture(t)
	before, _ := json.Marshal(m.config.Services)
	freq := 0
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: root, Radio: 1, Frequency: &freq})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := json.Marshal(m.config.Services)
	if string(before) != string(after) {
		t.Fatal("same-band edit cleared bindings")
	}
	off := false
	freq = 1
	badPower := 999
	w = callManagement(t, m, "POST", "radios", RadioSetting{AP: root, Radio: 1, Enabled: &off, Frequency: &freq, Power: &badPower, Advanced: &RadioAdvanced{Mode: 13}})
	after, _ = json.Marshal(m.config.Services)
	if w.Code != 202 || m.known[root].Capabilities[0].Band != "2.4 GHz" || string(before) != string(after) {
		t.Fatal("OFF did not bypass the frequency branch", w.Code, w.Body.String())
	}
}

func TestRadioFrequencyFailureDoesNotPublishInventoryOrBindings(t *testing.T) {
	for _, kind := range []string{"disk", "unsupported", "power", "mode"} {
		t.Run(kind, func(t *testing.T) {
			m, root, _ := frequencyFixture(t)
			freq := 1
			r := RadioSetting{AP: root, Radio: 1, Frequency: &freq}
			switch kind {
			case "disk":
				m.path = t.TempDir()
			case "unsupported":
				ap := m.known[root]
				ap.Capabilities[0].Alternate = nil
				m.known[root] = ap
			case "power":
				power := 20 // Valid on the old band, invalid on the alternate.
				r.Power = &power
			case "mode":
				a := defaultRadioAdvanced(m.known[root].Capabilities[0])
				r.Advanced = &a
			}
			before, _ := json.Marshal(m.config)
			inventory, _ := json.Marshal(m.known)
			w := callManagement(t, m, "POST", "radios", r)
			if w.Code == 202 {
				t.Fatal("invalid or failed switch succeeded")
			}
			after, _ := json.Marshal(m.config)
			afterInventory, _ := json.Marshal(m.known)
			if string(before) != string(after) || string(inventory) != string(afterInventory) {
				t.Fatal("rejected switch published partial state", w.Body.String())
			}
		})
	}
}

func frequencyRoleAP(role uint8, ap cweng.APStatus, parent string) cweng.APStatus {
	ap.MeshDevice, ap.MeshParent, ap.Encapsulated, ap.ProductType = true, "", false, 0
	switch role {
	case 0:
		ap.MeshDevice = false
	case 2:
		ap.ProductType = 3
	case 3:
		ap.ProductType = 1
	case 4:
		ap.MeshParent = parent
	case 5:
		ap.Encapsulated, ap.ProductType, ap.MeshParent = true, 1, parent
	case 6:
		ap.ProductType, ap.MeshParent = 1, parent
	case 7:
		ap.ProductType = 2
	case 8:
		ap.ProductType, ap.MeshParent = 3, parent
	}
	return ap
}

func TestRadioFrequencyRolePathsMatchOriginalCallbackVectors(t *testing.T) {
	b, err := os.ReadFile("../../docs/wserv-frequency-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Callbacks []struct {
			Role            uint8
			Radio           uint8
			Changed         bool
			AllocationError bool `json:"allocation_error"`
			SyncError       bool `json:"sync_error"`
			Trace           [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Callbacks) != 216 {
		t.Fatal("native vectors missing", err)
	}
	cases := 0
	for _, row := range evidence.Callbacks {
		if !row.Changed || row.AllocationError || row.SyncError {
			continue // Native allocator/DB failure behavior is not a Go error model.
		}
		cases++
		t.Run(fmt.Sprintf("role%d-radio%d", row.Role, row.Radio), func(t *testing.T) {
			m, _ := meshRestoreManager(t, t.TempDir())
			old := creationWLANAP("02:00:00:00:00:31")
			third := old.Capabilities[1]
			third.RadioID = 3
			old.Capabilities = append(old.Capabilities, third)
			old.Radios = 3
			old = frequencyRoleAP(row.Role, old, "parent")
			if roamingRole(old) != row.Role {
				t.Fatal("invalid fixture role")
			}
			ap := old
			ap.Capabilities = append([]cweng.RadioCapability{}, old.Capabilities...)
			if ap.Capabilities[row.Radio-1].Band == "2.4 GHz" {
				ap.Capabilities[row.Radio-1].Band = "5 GHz"
			} else {
				ap.Capabilities[row.Radio-1].Band = "2.4 GHz"
			}
			// No auto services: every later manual row survives. With an empty
			// direct CAP DB, the native copy path instead clears all target rows.
			m.config.Services = []Service{{ID: "manual", SSID: "Manual", Enabled: true, APBindings: []ServiceAPBinding{{old.ID, []ServiceRadioBinding{{1, 1, 10}, {2, 1, 10}, {3, 1, 10}}}, {"parent", nil}}}}
			parent := ap
			parent.ID, parent.MeshParent = "parent", ""
			known := map[string]cweng.APStatus{ap.ID: ap, parent.ID: parent}
			if err := m.frequencyWLANsLocked(&m.config, old, ap, row.Radio, known); err != nil {
				t.Fatal(err)
			}
			copyCAP := false
			for _, call := range row.Trace {
				var name string
				_ = json.Unmarshal(call[0], &name)
				copyCAP = copyCAP || name == "copy_cap"
			}
			for radio := uint8(1); radio <= 3; radio++ {
				want := !copyCAP && radio != row.Radio
				if (requestedWLAN(m.config.Services[0], ap.ID, radio) != 0) != want {
					t.Fatal("native remove/copy path differs", row.Role, row.Radio, radio, copyCAP, m.config.Services)
				}
			}
		})
	}
	if cases != 27 {
		t.Fatal("native success scenarios missing", cases)
	}
}

func TestRadioFrequencyDisabledAutoBindingsAndRootDescendants(t *testing.T) {
	m, root, _ := frequencyFixture(t)
	m.config.Services[0].Enabled = false
	old := m.known[root]
	ap, ok := old.WithRadioBand(1, "5 GHz")
	if !ok {
		t.Fatal("alternate missing")
	}
	known := map[string]cweng.APStatus{}
	for id, a := range m.known {
		known[id] = a
	}
	known[root] = ap
	// The intermediate role5 cannot receive a newly disabled row, while an
	// ordinary descendant already holding the identical row can retain it.
	for id, a := range known {
		if id != root {
			a.Capabilities = append([]cweng.RadioCapability{}, a.Capabilities...)
			a.Capabilities[0].Band = "5 GHz"
			known[id] = a
		}
	}
	if err := m.frequencyWLANsLocked(&m.config, old, ap, 1, known); err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(m.config.Services[0], root, 1) != 1 {
		t.Fatal("disabled auto service was incorrectly filtered")
	}
	for id, child := range known {
		if id == root {
			continue
		}
		if requestedWLAN(m.config.Services[1], id, 1) != 0 || requestedWLAN(m.config.Services[1], id, 2) != 1 {
			t.Fatal("descendant kept stale manual bindings", child, m.config.Services)
		}
	}
}

func TestRadioFrequencyRestoreKeepsSavedWLANRowsAndRemovalRestoresDefaultProfile(t *testing.T) {
	m, root, _ := frequencyFixture(t)
	freq := 1
	next := m.config
	next.Radios = []RadioSetting{{AP: root, Radio: 1, Frequency: &freq}}
	// A restored snapshot is already the logical database, not a new edit.
	next.Services, next.Templates = nil, nil
	if err := m.persistConfigLocked(next, managementRestore); err != nil {
		t.Fatal(err)
	}
	if m.known[root].Capabilities[0].Band != "5 GHz" || len(m.config.Services) != 0 {
		t.Fatal("restore replayed the RF edit callback")
	}
	next = m.config
	next.Radios = nil
	if err := m.persistConfigLocked(next, managementRestore); err != nil {
		t.Fatal(err)
	}
	if m.known[root].Capabilities[0].Band != "2.4 GHz" {
		t.Fatal("clearing the selector did not restore the original APDB profile")
	}
	original := RadioSetting{Frequency: &freq}
	cloned := cloneRadio(original)
	*cloned.Frequency = 0
	if *original.Frequency != 1 || reflect.DeepEqual(original, cloned) {
		t.Fatal("frequency selector was not deep copied")
	}
}

func TestRadioFrequencyRemovalMatchesOriginalNominalDatabaseVectors(t *testing.T) {
	b, err := os.ReadFile("../../docs/wserv-frequency-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Removals []struct {
			Mask        int `json:"auto_mask"`
			Whole       bool
			LookupError bool `json:"lookup_error"`
			NotifyError bool `json:"notify_error"`
			SlotError   bool `json:"slot_error"`
			Remaining   []int
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Removals) != 128 {
		t.Fatal("native removal vectors missing", err)
	}
	cases := 0
	for _, row := range evidence.Removals {
		if row.LookupError || row.SlotError || row.NotifyError {
			continue // No SQLite/lookup fault injection is claimed for Go.
		}
		cases++
		m, _ := meshRestoreManager(t, t.TempDir())
		ap := creationWLANAP("02:00:00:00:00:31")
		for i := range ap.Capabilities {
			ap.Capabilities[i].MaxSSID = 4
		}
		zero := uint16(0)
		for i := 0; i < 3; i++ {
			s := Service{ID: fmt.Sprint(i), SSID: fmt.Sprint(i), Enabled: false, APBindings: []ServiceAPBinding{{ap.ID, []ServiceRadioBinding{{1, uint8(i + 2), 10}, {2, uint8(i + 2), 10}}}}}
			if row.Mask&(1<<i) != 0 {
				s.AutoBindFrequencies = &zero
			}
			m.config.Services = append(m.config.Services, s)
		}
		if err := m.frequencyWLANsLocked(&m.config, ap, ap, 1, map[string]cweng.APStatus{ap.ID: ap}); err != nil {
			t.Fatal(err)
		}
		radio := uint8(2)
		if row.Whole {
			radio = 1
		}
		for i, s := range m.config.Services {
			want := row.Remaining[i+1] >= 0
			if (requestedWLAN(s, ap.ID, radio) != 0) != want {
				t.Fatal("native nominal remove result differs", row, i, s)
			}
		}
	}
	if cases != 16 {
		t.Fatal("missing nominal removal scenarios", cases)
	}
}

func TestRadioFrequencyPayloadOverridesResetAndRetainsEDCA(t *testing.T) {
	m, root, _ := frequencyFixture(t)
	ap := m.known[root]
	ap.GeneralCapabilities = []uint32{0, 1 << 29}
	m.known[root] = ap
	on := true
	old := defaultRadioAdvanced(ap.Capabilities[0])
	old.Beacon = 888
	old.EDCA = &EDCAConfig{Enabled: true, Queues: defaultEDCAQueues()}
	old.EDCA.Queues[0].AIFS = 7
	m.config.Radios = []RadioSetting{{AP: root, Radio: 1, Enabled: &on, Advanced: &old}}
	freq, channel := 1, 149
	payload := defaultRadioAdvanced(*ap.Capabilities[0].Alternate)
	payload.Beacon = 123
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: root, Radio: 1, Frequency: &freq, Channel: &channel, Advanced: &payload})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	r := radioByHDAPTest(t, m.config, m.known[root], 1)
	if *r.Channel != 149 || r.Advanced.Mode != 9 || r.Advanced.Beacon != 123 || r.Advanced.EDCA == nil || r.Advanced.EDCA.Queues[0].AIFS != 7 {
		t.Fatal("payload overlay or separate EDCA block was lost", r)
	}
}

func TestRadioFrequencyModelFactsDoNotReplayTheWebEditListener(t *testing.T) {
	m, root, reported := frequencyFixture(t)
	freq := 1
	selected, ok := reported.WithRadioBand(1, "5 GHz")
	if !ok {
		t.Fatal("alternate missing")
	}
	m.known[root] = selected
	m.config.Radios = []RadioSetting{{AP: root, Radio: 1, Frequency: &freq}}
	next := m.config
	next.Radios = nil // Model common reset clears the old per-AP selector.
	before, _ := json.Marshal(next.Services)
	next, known, err := m.prepareRadioFrequenciesLocked(next, managementAPEvent)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(next.Services)
	if known[root].Capabilities[0].Band != "2.4 GHz" || string(before) != string(after) {
		t.Fatal("model facts were mistaken for a JCS frequency edit")
	}
}
