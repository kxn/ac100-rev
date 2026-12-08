package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

func creationWLANAP(id string) cweng.APStatus {
	ap := cweng.APStatus{ID: id, MAC: id, ModelID: 123, Model: "Model", Radios: 2, Capabilities: hdapRadioCaps()}
	for i := range ap.Capabilities {
		ap.Capabilities[i].MaxSSID = 3
	}
	return ap
}

func TestCreationWLANMasksAndSlotsMatchOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/wserv-creation-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Masks []struct {
			Bands    []int
			Mask     uint16
			Selected []uint8
		} `json:"auto_masks"`
		Slots []struct {
			Scenario      string
			Initial       [][2]int
			Service, VLAN int
			Result        [][2]int `json:"result_slots"`
		} `json:"bind_slots"`
	}
	if err = json.Unmarshal(b, &evidence); err != nil {
		t.Fatal(err)
	}
	if len(evidence.Masks) != 80 || len(evidence.Slots) != 7 {
		t.Fatal("native creation evidence missing")
	}
	for _, r := range evidence.Masks {
		ap := cweng.APStatus{}
		for i, b := range r.Bands {
			ap.Capabilities = append(ap.Capabilities, cweng.RadioCapability{RadioID: uint8(i + 1), Band: map[int]string{0: "2.4 GHz", 1: "5 GHz", 2: "6 GHz"}[b]})
		}
		got := nativeAutoBindingRadios(ap, r.Mask)
		if len(got) != len(r.Selected) {
			t.Fatal(r, got)
		}
		for _, id := range r.Selected {
			if !got[id] {
				t.Fatal(r, got)
			}
		}
	}
	decode := func(src [][2]int) []wlanCopySlot {
		out := make([]wlanCopySlot, len(src))
		for i, r := range src {
			if r[0] >= 0 {
				out[i] = wlanCopySlot{fmt.Sprint(r[0]), r[1]}
			}
		}
		return out
	}
	for _, r := range evidence.Slots {
		if r.Scenario == "service_unused" || r.Scenario == "unfirm" {
			continue
		} // helper inputs are validated DB rows
		got := decode(r.Initial)
		autoBindWLANSlots(got, fmt.Sprint(r.Service), r.VLAN)
		if !reflect.DeepEqual(got, decode(r.Result)) {
			t.Fatal(r, got)
		}
	}
}

func TestTemplateWLANCreationCopiesOnceThenAutoBindsDisabledServices(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	ap := creationWLANAP("02:00:00:00:00:71")
	off := false
	maskBoth, maskTwo := uint16(257), uint16(1)
	aopts, bopts := serviceOptions(Service{}), serviceOptions(Service{})
	aopts.VLAN, bopts.VLAN = 200, 300
	m.config.Services = []Service{{ID: "manual", SSID: "Manual", Security: "open", Enabled: false, Radios: RadioList{1, 2}}, {ID: "auto", SSID: "Auto", Security: "open", Enabled: false, AutoBindFrequencies: &maskBoth, Options: &aopts}, {ID: "next", SSID: "Next", Security: "open", Enabled: true, AutoBindFrequencies: &maskTwo, Options: &bopts}}
	m.config.Templates = []APTemplate{{ID: "initial", Name: "Initial", ApplyOnJoin: true, ModelID: 123, Options: APOptions{Radios: []RadioSetting{{Radio: 2, Enabled: &off}}}, WLANBindings: []TemplateWLANBinding{{"manual", 1, 3, 21}, {"auto", 1, 2, 99}, {"manual", 2, 1, 222}}}}
	if err := m.registerAPJoin(ap, true); err != nil {
		t.Fatal(err)
	}
	cfg := m.snapshot()
	for _, s := range cfg.Services {
		switch s.ID {
		case "manual":
			if requestedWLAN(s, ap.ID, 1) != 3 {
				t.Fatal("disabled template service not inherited", s)
			}
			if ok, v := binding(s, ap.ID, 1); !ok || v != 21 {
				t.Fatal("template VLAN lost", s)
			}
			if ok, _ := binding(s, ap.ID, 2); ok {
				t.Fatal("disabled parent radio still inherited WLAN", s)
			}
		case "auto":
			if requestedWLAN(s, ap.ID, 1) != 2 || requestedWLAN(s, ap.ID, 2) != 1 {
				t.Fatal("disabled automatic service did not occupy native DB slots", s)
			}
			if _, v := binding(s, ap.ID, 1); v != 200 {
				t.Fatal("automatic default VLAN did not replace inherited VLAN", s)
			}
		case "next":
			if requestedWLAN(s, ap.ID, 1) != 1 {
				t.Fatal("automatic binding did not use first free slot", s)
			}
		}
	}
	before, _ := json.Marshal(cfg.Services)
	version := m.config.Version
	m.config.Templates[0].WLANBindings = []TemplateWLANBinding{{"manual", 1, 1, 999}}
	if err := m.registerAPJoin(ap, true); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(m.snapshot().Services)
	if string(before) != string(after) || m.config.Version != version {
		t.Fatal("reconnect repeated template/firm processing")
	}
	restored, _ := meshRestoreManager(t, filepath.Dir(m.path))
	if !reflect.DeepEqual(wlanPolicyServices(cfg.Services), wlanPolicyServices(restored.snapshot().Services)) {
		t.Fatal("creation rows lost on restart")
	}
}

func TestHDAPTemplateWLANsInitializeBothHalvesBeforeCallbacks(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	low, high := "02:00:00:00:00:81", "02:00:00:00:00:83"
	m.config.Services = []Service{{ID: "s", SSID: "Service", Security: "open", Enabled: true, Radios: RadioList{1, 2}}}
	m.config.Templates = []APTemplate{{ID: "t", Name: "Initial", ApplyOnJoin: true, ModelID: 123, WLANBindings: []TemplateWLANBinding{{"s", 1, 3, 42}}}}
	caps := creationWLANAP(low).Capabilities
	entry := &cweng.APEntry{MAC: high, HDAPPeerMAC: low, HDAPDirection: 2, HDAPPairReported: true, HDAPModel: true, ModelID: 123, Model: "HDAPTest", Capabilities: caps, ConnectionTime: time.Now()}
	callbacks := 0
	if err := m.UpsertPreparedAP(entry, func() error { return nil }, func(e *cweng.APEntry, first bool) error {
		callbacks++
		for _, id := range []string{low, high} {
			if requestedWLAN(m.config.Services[0], id, 1) != 3 {
				t.Fatal("one HDAP half lacks WLAN DB before initialization callback", id)
			}
		}
		return m.registerAPJoin(e.OfflineStatus(), first)
	}); err != nil {
		t.Fatal(err)
	}
	if callbacks != 2 {
		t.Fatal("missing paired callbacks", callbacks)
	}
	m.config.Templates[0].WLANBindings = []TemplateWLANBinding{}
	again := &cweng.APEntry{MAC: low, HDAPPeerMAC: high, HDAPDirection: 1, HDAPPairReported: true, HDAPModel: true, ModelID: 123, Capabilities: caps, ConnectionTime: time.Now()}
	if err := m.UpsertPreparedAP(again, func() error { return nil }, func(e *cweng.APEntry, first bool) error { return m.registerAPJoin(e.OfflineStatus(), first) }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{low, high} {
		if requestedWLAN(m.config.Services[0], id, 1) != 3 {
			t.Fatal("peer Join replayed template WLANs")
		}
	}
}

func TestChildFirstFirmSyncUsesParentDBBeforePhysicalWLANs(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	parent := creationWLANAP("02:00:00:00:00:a1")
	child := creationWLANAP("02:00:00:00:00:a3")
	m.known[parent.ID] = parent
	child.MeshParent, child.Encapsulated, child.ProductType = parent.ID, true, 1
	m.config.Services = []Service{{ID: "s", SSID: "Service", Security: "open", Enabled: true, Radios: RadioList{1, 2}, APBindings: []ServiceAPBinding{{parent.ID, []ServiceRadioBinding{{1, 3, 200}, {2, 2, 200}}}}}}
	if err := m.registerAPJoin(child, true); err != nil {
		t.Fatal(err)
	}
	if len(m.assignments[parent.ID]) != 0 {
		t.Fatal("fixture already has physical source reservations")
	}
	s := m.config.Services[0]
	if requestedWLAN(s, child.ID, 1) != 1 || requestedWLAN(s, child.ID, 2) != 1 {
		t.Fatal("role5 child did not receive common DB prefix before CAP apply", s)
	}
	if ok, v := binding(s, child.ID, 1); !ok || v != 0 {
		t.Fatal("common prefix VLAN incorrect")
	}
	m.config.Services[0].APBindings[0].Radios[0].VLAN = 400
	if err := m.registerAPJoin(child, true); err != nil {
		t.Fatal(err)
	}
	if _, v := binding(m.config.Services[0], child.ID, 1); v != 0 {
		t.Fatal("reconnect replayed firm sync")
	}
	// Native ignores failed child sync; missing model data must not reject Join.
	missing := creationWLANAP("02:00:00:00:00:a5")
	missing.MeshParent, missing.Encapsulated, missing.ProductType = "absent", true, 1
	if err := m.registerAPJoin(missing, true); err != nil {
		t.Fatal("failed parent lookup rejected child Join", err)
	}
}

func TestTemplateWLANEditsPreserveRowsAndDoNotReplayExistingAPs(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	m.config.Services = []Service{{ID: "s", SSID: "Service", Security: "open", Enabled: true, Radios: RadioList{1}}}
	template := APTemplate{ID: "t", Name: "Template", ApplyOnJoin: true, ModelID: 123, WLANBindings: []TemplateWLANBinding{{"s", 1, 3, 20}}}
	m.config.Templates = []APTemplate{template}
	key := configurationDispatchKey(m.config)
	wireless := wirelessConfigKey(m.config)
	template.WLANBindings = nil
	if w := callManagement(t, m, "POST", "templates", template); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(m.config.Templates[0].WLANBindings) != 1 {
		t.Fatal("AP option edit erased WLAN template")
	}
	template.WLANBindings = []TemplateWLANBinding{}
	if w := callManagement(t, m, "POST", "templates", template); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if m.config.Templates[0].WLANBindings == nil || configurationDispatchKey(m.config) != key || wirelessConfigKey(m.config) != wireless {
		t.Fatal("future template edit changed existing AP dispatch")
	}
	b, _ := json.Marshal(m.config)
	var cfg Config
	_ = json.Unmarshal(b, &cfg)
	if cfg.Templates[0].WLANBindings == nil {
		t.Fatal("empty native rows collapsed into legacy unknown template")
	}
	cfg.Templates[0].WLANBindings = []TemplateWLANBinding{{"missing", 1, 1, 20}}
	if err := validateConfig(cfg); err == nil {
		t.Fatal("unknown template service accepted")
	}
	m.config.Services[0].Deleting = true
	m.config.Services[0].Enabled = false
	m.config.Templates[0].WLANBindings = []TemplateWLANBinding{{"s", 1, 3, 20}}
	m.finishDeletions()
	if len(m.config.Services) != 0 || len(m.config.Templates[0].WLANBindings) != 0 || m.config.Templates[0].WLANBindings == nil {
		t.Fatal("service deletion left stale template references")
	}
}

func TestTemplateWLANCreationFailureNeverPublishesPartialRows(t *testing.T) {
	for _, failure := range []string{"capacity", "persistence"} {
		t.Run(failure, func(t *testing.T) {
			m, _ := meshRestoreManager(t, t.TempDir())
			ap := creationWLANAP("02:00:00:00:00:b1")
			m.config.Services = []Service{{ID: "s", SSID: "Service", Security: "open", Enabled: true, Radios: RadioList{1}}}
			slot := uint8(2)
			if failure == "capacity" {
				slot = 4
			} else {
				m.path = t.TempDir()
			}
			m.config.Templates = []APTemplate{{ID: "t", Name: "Initial", ApplyOnJoin: true, ModelID: 123, WLANBindings: []TemplateWLANBinding{{"s", 1, slot, 20}}}}
			before, _ := json.Marshal(m.config)
			if err := m.registerAPJoin(ap, true); err == nil {
				t.Fatal("invalid creation succeeded")
			}
			after, _ := json.Marshal(m.config)
			if string(before) != string(after) || len(m.assignments) != 0 {
				t.Fatal("failed initialization published or reserved partial bindings")
			}
		})
	}
}
