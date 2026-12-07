package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"uacgo/cweng"
)

func switchableFrequencyAP(id string, bands []int) cweng.APStatus {
	ap := creationWLANAP(id)
	ap.Capabilities = nil
	for i, band := range bands {
		profiles := hdapRadioCaps()
		c, alternate := profiles[band], profiles[1-band]
		c.RadioID, alternate.RadioID = uint8(i+1), uint8(i+1)
		c.MaxSSID, alternate.MaxSSID = 3, 3
		c.Alternate = &alternate
		ap.Capabilities = append(ap.Capabilities, c)
	}
	ap.Radios = len(bands)
	return ap
}

func frequencyInheritedRows(ap cweng.APStatus, enabled int) []RadioSetting {
	var rows []RadioSetting
	for i, c := range ap.Capabilities {
		r := modelResetRadio(ap, c, enabled&(1<<i) != 0, RadioSetting{})
		r.Advanced.Beacon = 123 + i
		rows = append(rows, r)
	}
	return rows
}

func TestFrequencyInheritanceMatchesOriginalListenerAndRowWrites(t *testing.T) {
	b, err := os.ReadFile("../../docs/frequency-inheritance-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Copy    bool
			Enabled int   `json:"enabled_mask"`
			Source  []int `json:"source_bands"`
			Target  []int `json:"target_bands"`
			Output  []struct {
				Radio         uint8
				Band, Enabled int
			}
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 128 {
		t.Fatal("native joined-listener evidence missing", err)
	}
	for index, row := range evidence.Rows {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			m, _ := testController(t)
			source := switchableFrequencyAP("02:00:00:00:00:41", row.Source)
			target := switchableFrequencyAP("02:00:00:00:00:11", row.Target)
			rows := frequencyInheritedRows(source, row.Enabled)
			if row.Copy {
				m.known[source.ID], m.known[target.ID] = source, target
				m.config.APProfiles = []APProfile{{AP: source.ID, Name: "Source"}, {AP: target.ID, Name: "Target"}}
				m.config.Radios = rows
				w := callManagement(t, m, "POST", "aps/"+source.ID+"/copy", map[string]any{"targets": []string{target.ID}, "radios": true})
				if w.Code != 202 {
					t.Fatal(w.Code, w.Body.String())
				}
			} else {
				for i := range rows {
					rows[i].AP = ""
				}
				m.config.Templates = []APTemplate{{ID: "model", Name: "Default", ModelID: 123, ApplyOnJoin: true, Options: APOptions{Radios: rows}}}
				if err := m.registerAPJoin(target, true); err != nil {
					t.Fatal(err)
				}
			}
			view, err := radioFrequencyAP(m.config, target)
			if err != nil {
				t.Fatal(err)
			}
			for i, expected := range row.Output {
				got := radioByHDAPTest(t, m.config, view, expected.Radio)
				if radioBand(view, expected.Radio) != expected.Band || got.Enabled == nil || *got.Enabled != (expected.Enabled != 0) {
					t.Fatal("frequency/enable differs from original copied common block", row, got, view.Capabilities)
				}
				if row.Enabled&(1<<i) != 0 && got.Advanced.Beacon != 123+i {
					t.Fatal("common profile was reset instead of inherited", got)
				}
			}
		})
	}
}

func TestFrequencyCopyDoesNotReplayJCSRemovalOnIdenticalDisabledWLAN(t *testing.T) {
	m, _ := testController(t)
	source := switchableFrequencyAP("02:00:00:00:00:41", []int{1, 1})
	target := switchableFrequencyAP("02:00:00:00:00:11", []int{0, 1})
	m.known[source.ID], m.known[target.ID] = source, target
	m.config.APProfiles = []APProfile{{AP: source.ID, Name: "Source"}, {AP: target.ID, Name: "Target"}}
	m.config.Radios = frequencyInheritedRows(source, 3)
	m.config.Services = []Service{{ID: "disabled", SSID: "Disabled", Security: "open", Enabled: false, Radios: RadioList{1, 2}, APBindings: []ServiceAPBinding{{source.ID, []ServiceRadioBinding{{1, 1, 20}}}, {target.ID, []ServiceRadioBinding{{1, 1, 20}}}}}}
	w := callManagement(t, m, "POST", "aps/"+source.ID+"/copy", map[string]any{"targets": []string{target.ID}, "radios": true})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if requestedWLAN(m.config.Services[0], target.ID, 1) != 1 || m.known[target.ID].Capabilities[0].Band != "5 GHz" {
		t.Fatal("event8 RF inheritance replayed the JCS frequency listener", m.config.Services, m.known[target.ID])
	}
}

func TestFrequencyTemplateIsFrozenAtCreationAndSkipsDisabledSource(t *testing.T) {
	m, _ := testController(t)
	ap := switchableFrequencyAP("02:00:00:00:00:11", []int{0, 1})
	source := switchableFrequencyAP("source", []int{1, 0})
	rows := frequencyInheritedRows(source, 1)
	for i := range rows {
		rows[i].AP = ""
	}
	m.config.Templates = []APTemplate{{ID: "model", Name: "Default", ModelID: 123, ApplyOnJoin: true, Options: APOptions{Radios: rows}}}
	if err := m.registerAPJoin(ap, true); err != nil {
		t.Fatal(err)
	}
	view, err := radioFrequencyAP(m.config, ap)
	if err != nil {
		t.Fatal(err)
	}
	if radioBand(view, 1) != 1 || radioBand(view, 2) != 1 {
		t.Fatal("disabled template row changed the target default band", view)
	}
	m.known[ap.ID] = view
	newBand := 0
	m.config.Templates[0].Options.Radios[0].Frequency = &newBand
	if err := m.registerAPJoin(ap, true); err != nil {
		t.Fatal(err)
	}
	view, err = radioFrequencyAP(m.config, ap)
	if err != nil || radioBand(view, 1) != 1 {
		t.Fatal("reconnect adopted the edited creation template", err, view)
	}
}

func TestFrequencyCopyFailurePreservesTargetProfileAndWLANs(t *testing.T) {
	for _, kind := range []string{"disk", "missing-band"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := testController(t)
			source := switchableFrequencyAP("02:00:00:00:00:41", []int{1, 1})
			target := switchableFrequencyAP("02:00:00:00:00:11", []int{0, 1})
			if kind == "missing-band" {
				target.Capabilities[0].Alternate = nil
			} else {
				m.path = t.TempDir()
			}
			m.known[source.ID], m.known[target.ID] = source, target
			m.config.APProfiles = []APProfile{{AP: source.ID, Name: "Source"}, {AP: target.ID, Name: "Target"}}
			m.config.Radios = frequencyInheritedRows(source, 3)
			before, _ := json.Marshal(m.config)
			inventory, _ := json.Marshal(m.known)
			w := callManagement(t, m, "POST", "aps/"+source.ID+"/copy", map[string]any{"targets": []string{target.ID}, "radios": true})
			if w.Code == 202 {
				t.Fatal("failed/unsupported copy succeeded")
			}
			after, _ := json.Marshal(m.config)
			afterInventory, _ := json.Marshal(m.known)
			if string(before) != string(after) || string(inventory) != string(afterInventory) {
				t.Fatal("failed copy leaked selected capability or bindings")
			}
		})
	}
}

func TestFrequencyModelResetUsesDefaultInsteadOfInheritedAlternate(t *testing.T) {
	m, _, child, _ := refreshFixture(t)
	old := m.known[child]
	ap := switchableFrequencyAP(child, []int{0, 1})
	ap.ModelID, ap.MeshDevice, ap.ProductType, ap.MeshParent = old.ModelID+1, true, 1, old.MeshParent
	band := 1
	m.config.APProfiles = []APProfile{{AP: child, Options: APOptions{Radios: []RadioSetting{{Radio: 1, Frequency: &band}}}}}
	projected, err := radioFrequencyAP(m.config, ap)
	if err != nil {
		t.Fatal(err)
	}
	next := m.config
	if !m.resetModelJoinRadiosLocked(&next, old, projected) {
		t.Fatal("missing model reset")
	}
	view, err := radioFrequencyAP(next, projected)
	if err != nil {
		t.Fatal(err)
	}
	got := radioByHDAPTest(t, next, view, 1)
	if radioBand(view, 1) != 0 || got.Frequency == nil || *got.Frequency != 0 || got.Advanced.Mode != 6 {
		t.Fatal("old template alternate survived model default reset", got, view)
	}
}

func TestFrequencyModelResetPublishesDefaultBeforeWLANModelCallback(t *testing.T) {
	m, root, child, _ := refreshFixture(t)
	old := switchableFrequencyAP(child, []int{0, 1})
	old.ModelID, old.MeshDevice, old.ProductType, old.Encapsulated, old.MeshParent = 123, true, 1, true, root
	m.known[child] = old
	band := 1
	m.config.APProfiles = []APProfile{{AP: child, Options: APOptions{Radios: []RadioSetting{{Radio: 1, Frequency: &band}}}}}
	m.config.Services = []Service{
		{ID: "low", SSID: "Low", Security: "open", Enabled: true, Radios: RadioList{1, 2}, APBindings: []ServiceAPBinding{{root, []ServiceRadioBinding{{1, 1, 10}}}}},
		{ID: "high", SSID: "High", Security: "open", Enabled: true, Radios: RadioList{1, 2}, APBindings: []ServiceAPBinding{{root, []ServiceRadioBinding{{2, 1, 20}}}}},
	}
	m.config.Templates = nil
	ap := old
	ap.ModelID++
	ap.Encapsulated = false
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(m.config.Services[0], child, 1) != 1 || requestedWLAN(m.config.Services[1], child, 1) != 0 {
		t.Fatal("WLAN model callback read the old alternate band", m.config.Services)
	}
}

func TestFrequencyTemplateServiceRefreshUsesStoredRadioBands(t *testing.T) {
	m, root, _ := frequencyFixture(t)
	ap := m.known[root]
	ap.Capabilities[0].Alternate.MaxSSID = 3
	m.known[root] = ap
	band := 1
	m.config.Templates[0].Options.Radios = []RadioSetting{{Radio: 1, Frequency: &band}}
	next := m.config
	if !m.refreshTemplateWLANLocked(&next, next.Services[0], WLANRefreshTarget{Template: "template", Kind: "refresh"}, m.known) {
		t.Fatal("template did not resolve")
	}
	for _, b := range next.Templates[0].WLANBindings {
		if b.Service == "a" && b.Radio == 2 {
			t.Fatal("template auto-binding ranked radios using the live model's default band", next.Templates[0].WLANBindings)
		}
	}
}

func TestFrequencyTemplateEditReplaysNativeRoleZeroListener(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		m, root, _ := frequencyFixture(t)
		before, _ := json.Marshal(m.config.Services)
		band := 1
		updated := m.config.Templates[0]
		updated.Options.Radios = []RadioSetting{{Radio: 1, Frequency: &band}}
		if disabled {
			off := false
			updated.Options.Radios[0].Enabled = &off
		}
		w := callManagement(t, m, "POST", "templates", updated)
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		saved := m.config.Templates[0]
		if disabled {
			if saved.Options.Radios[0].Frequency == nil || *saved.Options.Radios[0].Frequency != 0 {
				t.Fatal("OFF changed a template's physical frequency")
			}
		} else {
			if saved.Options.Radios[0].Advanced == nil || saved.Options.Radios[0].Advanced.Mode != 9 {
				t.Fatal("template frequency did not reset the common mode")
			}
			for _, r := range saved.WLANBindings {
				if r.Radio == 1 && (r.Service != "a" || r.WLAN != 1) || r.Radio == 2 && r.Service == "a" {
					t.Fatal("template frequency callback omitted ALL/AUTO removal", saved.WLANBindings)
				}
			}
		}
		after, _ := json.Marshal(m.config.Services)
		if string(before) != string(after) || m.known[root].Capabilities[0].Band != "2.4 GHz" {
			t.Fatal("editing creation template changed existing AP rows")
		}
	}
}

func TestFrequencyTemplateEditFailureDoesNotPublishPlannedBindings(t *testing.T) {
	m, _, _ := frequencyFixture(t)
	band := 1
	updated := m.config.Templates[0]
	updated.Options.Radios = []RadioSetting{{Radio: 1, Frequency: &band}}
	before, _ := json.Marshal(m.config)
	m.path = t.TempDir()
	w := callManagement(t, m, "POST", "templates", updated)
	if w.Code == 202 {
		t.Fatal("failed template save succeeded")
	}
	after, _ := json.Marshal(m.config)
	if string(before) != string(after) {
		t.Fatal("failed template save changed RF/WLAN rows")
	}
}

func TestFrequencyMultipleEditsExposeEachCAPStateToDescendantCallbacks(t *testing.T) {
	m, _ := testController(t)
	root := switchableFrequencyAP("02:00:00:00:00:11", []int{0, 1})
	root.MeshDevice = true
	child := switchableFrequencyAP("02:00:00:00:00:13", []int{0, 1})
	child.MeshDevice, child.MeshParent = true, root.ID
	m.known[root.ID], m.known[child.ID] = root, child
	mask := uint16(257)
	m.config.Services = []Service{{ID: "off", SSID: "Off", Security: "open", Radios: RadioList{1, 2}, AutoBindFrequencies: &mask, APBindings: []ServiceAPBinding{{root.ID, []ServiceRadioBinding{{1, 1, 0}, {2, 1, 0}}}, {child.ID, []ServiceRadioBinding{{1, 1, 0}, {2, 1, 0}}}}}}
	next := m.config
	requested := switchableFrequencyAP(root.ID, []int{1, 0})
	next.Radios = frequencyInheritedRows(requested, 3)
	next, _, err := m.prepareRadioFrequenciesLocked(next, managementUser)
	if err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(next.Services[0], child.ID, 1) != 0 || requestedWLAN(next.Services[0], child.ID, 2) != 1 {
		t.Fatal("descendant saw the final CAP bands before the first RF callback", next.Services)
	}
	if requestedWLAN(m.config.Services[0], child.ID, 1) != 1 || radioBand(m.known[root.ID], 1) != 0 {
		t.Fatal("planning published intermediate state")
	}
}
