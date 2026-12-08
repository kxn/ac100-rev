package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestWLANCopySlotsMatchOriginalInstructions(t *testing.T) {
	var evidence struct {
		Ordinary []wlanNativeSlotCase `json:"ordinary_slots"`
		Role5    []wlanNativeSlotCase `json:"role5_slots"`
	}
	b, err := os.ReadFile("../../docs/wserv-copy-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &evidence); err != nil {
		t.Fatal(err)
	}
	if len(evidence.Ordinary) != 40 || len(evidence.Role5) != 40 {
		t.Fatal("native scenarios missing")
	}
	for _, row := range append(evidence.Ordinary, evidence.Role5...) {
		decode := func(raw [][2]int) []wlanCopySlot {
			out := make([]wlanCopySlot, len(raw))
			for i, r := range raw {
				if r[0] >= 0 {
					out[i] = wlanCopySlot{fmt.Sprint(r[0]), r[1]}
				}
			}
			return out
		}
		source, target := decode(row.Parent[:row.ParentCapacity]), decode(row.Old[:row.TargetCapacity])
		enabled := map[string]bool{"0": true, "1": row.Enabled == 1, "2": true, "3": true, "4": true}
		got := syncWLANCopySlots(source, target, enabled)
		if row.Role5 {
			got = syncRole5WLANCopySlots(source, target, []string{"0"}, enabled)
		}
		if want := decode(row.Result[:row.TargetCapacity]); !reflect.DeepEqual(got, want) {
			t.Fatalf("native row %+v: got %+v want %+v", row, got, want)
		}
	}
}

type wlanNativeSlotCase struct {
	Parent, Old, Result [][2]int
	ParentCapacity      int  `json:"parent_capacity"`
	TargetCapacity      int  `json:"target_capacity"`
	Enabled             int  `json:"service1_enabled"`
	Role5               bool `json:"role5"`
}

func TestWLANCopyFrequencyMapMatchesOriginalInstructions(t *testing.T) {
	// The firmware report keeps explicit band names to distinguish frequency
	// ordinal selection from the RF-copy callback's different radio-ID mapping.
	b, err := os.ReadFile("../../docs/wserv-copy-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Source  []int `json:"source_bands"`
			Target  []int `json:"target_bands"`
			Enabled int   `json:"common_enabled"`
			Role    int
			Calls   []struct {
				Parent, Child uint32
				Common        []int
				Prefix        [][2]int
			}
		} `json:"ap_mapping"`
	}
	if err = json.Unmarshal(b, &evidence); err != nil {
		t.Fatal(err)
	}
	if len(evidence.Rows) != 16 {
		t.Fatal("native AP mapping cases missing")
	}
	status := func(bands []int) cweng.APStatus {
		ap := cweng.APStatus{}
		for i, b := range bands {
			ap.Capabilities = append(ap.Capabilities, cweng.RadioCapability{RadioID: uint8(i + 1), Band: map[int]string{0: "2.4 GHz", 1: "5 GHz", 2: "6 GHz"}[b], MaxSSID: 4})
		}
		return ap
	}
	for _, r := range evidence.Rows {
		source, target := status(r.Source), status(r.Target)
		source.ID, target.ID = "source", "target"
		if r.Role == 5 {
			target.Encapsulated, target.ProductType = true, 1
		}
		cfg := Config{}
		for id := 0; id < 5; id++ {
			s := Service{ID: fmt.Sprint(id), Enabled: id != 0 || r.Enabled == 1}
			rows := []ServiceRadioBinding{}
			for i := range source.Capabilities {
				if id == 0 {
					rows = append(rows, ServiceRadioBinding{uint8(i + 1), 2, 10})
				}
				if id == i+1 {
					rows = append(rows, ServiceRadioBinding{uint8(i + 1), 1, 20 + i})
				}
			}
			s.APBindings = []ServiceAPBinding{{source.ID, rows}}
			if id == 0 {
				rows = nil
				for i := range target.Capabilities {
					if i%2 == 1 {
						rows = append(rows, ServiceRadioBinding{uint8(i + 1), 1, 77})
					}
				}
				s.APBindings = append(s.APBindings, ServiceAPBinding{target.ID, rows})
			}
			cfg.Services = append(cfg.Services, s)
		}
		m := &Manager{}
		if err := m.copyAPWLANBindingsLocked(&cfg, source, target); err != nil {
			t.Fatal(err)
		}
		for i, c := range target.Capabilities {
			id := meshParentRadio(c, source, target)
			if c.Band != "2.4 GHz" && c.Band != "5 GHz" {
				id = 0
			}
			want := uint32(0xffffffff)
			if id != 0 {
				want = 0x10 | uint32(id)
			}
			if r.Calls[i].Parent != want {
				t.Fatal(r, want)
			}
			for n, id := range r.Calls[i].Common {
				s := cfg.Services[id]
				bound, vlan := binding(s, target.ID, c.RadioID)
				if !bound || requestedWLAN(s, target.ID, c.RadioID) != uint8(n+1) || vlan != r.Calls[i].Prefix[n][1] {
					t.Fatal("role5 prefix differs from original coordinator", r, i, s)
				}
			}
		}
	}
}

func TestAPCopyWLANBindingsPreserveSlotsVLANAndDescendants(t *testing.T) {
	m, source, target := copyFixture(t)
	for _, id := range []string{source, target} {
		ap := m.known[id]
		ap.Radios = 2
		ap.RadioModes = []cweng.RadioMode{{ID: 7, Radios: []uint8{1, 2}}}
		ap.Capabilities = hdapRadioCaps()
		for i := range ap.Capabilities {
			ap.Capabilities[i].MaxSSID = 4
		}
		m.known[id] = ap
	}
	child, leaf := "02:00:00:00:00:c1", "02:00:00:00:00:c2"
	for id, parent := range map[string]string{child: target, leaf: child} {
		ap := m.known[target]
		ap.ID, ap.MAC, ap.MeshParent, ap.MeshDevice, ap.ProductType = id, id, parent, true, 1
		ap.Encapsulated = id == child
		m.known[id] = ap
	}
	mask := uint16(0x101)
	options := serviceOptions(Service{})
	options.VLAN = 44
	m.config.Services = []Service{
		{ID: "a", SSID: "A", Security: "open", Enabled: true, Radios: RadioList{1, 2}, APs: []string{source}, Bindings: []ServiceBinding{{source, 2, 22}}},
		{ID: "b", SSID: "B", Security: "open", Enabled: false, Radios: RadioList{1, 2}, Bindings: []ServiceBinding{{source, 1, 11}, {target, 1, 11}}},
		{ID: "c", SSID: "C", Security: "open", Enabled: true, Radios: RadioList{1, 2}, APs: []string{target}, Bindings: []ServiceBinding{{target, 1, 33}}},
		{ID: "d", SSID: "D", Security: "open", Enabled: true, AutoBindFrequencies: &mask, Options: &options},
	}
	m.assignments = WLANAssignments{source: {"a": {2: 3}, "b": {1: 1}, "d": {1: 4, 2: 1}}, target: {"b": {1: 1}, "c": {1: 2}}}
	before, _ := json.Marshal(m.config)
	path := m.path
	m.path = t.TempDir()
	w := callManagement(t, m, "POST", "aps/"+source+"/copy", map[string]any{"targets": []string{target}})
	m.path = path
	after, _ := json.Marshal(m.config)
	if w.Code != 400 || string(before) != string(after) {
		t.Fatal("failed save published bindings", w.Code, w.Body.String())
	}
	w = callManagement(t, m, "POST", "aps/"+source+"/copy", map[string]any{"targets": []string{target}})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg := m.snapshot()
	for _, s := range cfg.Services {
		switch s.ID {
		case "a":
			if ok, v := binding(s, target, 2); !ok || v != 22 || requestedWLAN(s, target, 2) != 3 || !serviceTargets(s, target, cfg) {
				t.Fatal("AP copy missed source-only service", s)
			}
			if requestedWLAN(s, leaf, 2) != 3 {
				t.Fatal("grandchild did not sync from the CAP", s)
			}
		case "b":
			if ok, v := binding(s, target, 1); !ok || v != 11 || requestedWLAN(s, target, 1) != 1 {
				t.Fatal("identical disabled service lost its DB binding", s)
			}
		case "c":
			if serviceTargets(s, target, cfg) {
				t.Fatal("old target-only binding survived copy", s)
			}
		case "d":
			if requestedWLAN(s, target, 1) != 4 || requestedWLAN(s, child, 1) != 1 || requestedWLAN(s, leaf, 1) != 4 {
				t.Fatal("role5 prefix or recursive root source incorrect", s)
			}
			if ok, v := binding(s, child, 1); !ok || v != 0 {
				t.Fatal("role5 shared prefix VLAN is not zero", s)
			}
			future := m.known[target]
			future.ID = "future"
			if !serviceTargets(s, future.ID, cfg) || !selectedServiceRadios(s, future)[1] || s.AutoBindFrequencies == nil || *s.AutoBindFrequencies != mask {
				t.Fatal("copy changed future AP auto binding", s)
			}
		}
	}
	backup := hdapConfigurationBackup(t, m)
	restored, _ := meshRestoreManager(t, t.TempDir())
	if w = callManagement(t, restored, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Restore rebuilds checksum source bytes; the copied binding/policy rows
	// must remain equivalent independently of that internal provenance.
	if !reflect.DeepEqual(wlanPolicyServices(cfg.Services), wlanPolicyServices(restored.snapshot().Services)) {
		t.Fatal("backup restore lost copied DB bindings")
	}
	pruned := pruneRemovedAPConfig(cfg, map[string]bool{target: true, child: true, leaf: true})
	for _, s := range pruned.Services {
		if len(s.APBindings) != 0 {
			t.Fatal("deleted AP retained independent bindings")
		}
	}
}

func TestCopiedWLANMigrationStagesInOneBatchAndReplaysAfterRestart(t *testing.T) {
	m, e := testController(t)
	fake, ap := newDeferredAP(t, e)
	for i := range ap.Capabilities {
		ap.Capabilities[i].MaxSSID = 4
	}
	s := Service{ID: "office", SSID: "Office", Security: "open", Enabled: true, Radios: RadioList{1}}
	cfg := Config{Version: 1, Services: []Service{s}}
	m.config = cfg
	ctx, cancel := context.WithTimeout(cweng.PinAP(context.Background(), ap), 5*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	if m.assigned(ap.ID, s.ID, 1) != 1 {
		t.Fatal("initial binding missing")
	}
	s.APBindings = []ServiceAPBinding{{ap.ID, []ServiceRadioBinding{{1, 3, 20}}}}
	cfg = Config{Version: 2, Services: []Service{s}}
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	if err := atomicJSON(m.path, cfg); err != nil {
		t.Fatal(err)
	}
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	if m.assigned(ap.ID, s.ID, 1) != 3 {
		t.Fatal("copied migration did not stage its destination in the same batch")
	}
	if m.admitStation(ap.ID, 1, 1) {
		t.Fatal("old reserved slot still accepted association after DB copy")
	}
	restored, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(restored.config.Services[0], ap.ID, 1) != 3 || restored.assigned(ap.ID, s.ID, 1) != 3 {
		t.Fatal("restart lost desired binding or its single-batch assignment")
	}
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	if m.assigned(ap.ID, s.ID, 1) != 3 {
		t.Fatal("temporary disable stayed cached after settlement")
	}
	if !m.admitStation(ap.ID, 1, 3) {
		t.Fatal("new copied slot cannot accept association")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.active[[2]byte{1, 1}] != "" || fake.active[[2]byte{1, 3}] != "Office" {
		t.Fatal("physical AP slot migration missing", fake.active)
	}
}

func TestCopiedWLANConsumersRejectOldReservations(t *testing.T) {
	m, _, ap := copyFixture(t)
	s := Service{ID: "s", SSID: "Copied", Security: "open", Enabled: true, Radios: RadioList{1}, APBindings: []ServiceAPBinding{{ap, []ServiceRadioBinding{{1, 3, 20}}}}}
	m.config.Services = []Service{s}
	m.config.Version = 4
	m.assignments = WLANAssignments{ap: {"s": {1: 1}}}
	m.owned[ap] = map[uint8]map[uint8]bool{1: {1: true}, 3: {1: true}}
	m.settled[ap] = "ready"
	m.settledVersions[ap] = 4
	if id, _ := m.resolveClientService(ap, 1, 1); id != "" {
		t.Fatal("client identity resolved old reservation")
	}
	if _, ok := m.resolveServiceVLAN(ap, 1, 1); ok {
		t.Fatal("MLO response used old reserved VLAN")
	}
	m.mu.Lock()
	old := m.serviceForSlotLocked(ap, 1, 1)
	m.assignments[ap]["s"][1] = 3
	m.mu.Unlock()
	if old != nil {
		t.Fatal("roaming/PMK lookup used the superseded slot")
	}
	if id, _ := m.resolveClientService(ap, 1, 3); id != "s" {
		t.Fatal("new committed slot not resolved")
	}
	if vlan, ok := m.resolveServiceVLAN(ap, 1, 3); !ok || vlan != 20 {
		t.Fatal("new copied VLAN not resolved", vlan, ok)
	}
}

func TestAPCopiedBindingsValidateAndSurviveServiceEdits(t *testing.T) {
	m, _, target := copyFixture(t)
	s := Service{ID: "s", SSID: "Service", Security: "open", Enabled: true, Radios: RadioList{1}, APBindings: []ServiceAPBinding{{target, []ServiceRadioBinding{{1, 3, 20}}}}}
	m.config.Services = []Service{s}
	bad := s
	bad.ID = "other"
	if err := validateConfig(Config{Services: []Service{s, bad}}); err == nil {
		t.Fatal("duplicate copied WLAN slot accepted")
	}
	deleted := bad
	deleted.Enabled, deleted.Deleting = false, true
	if err := validateConfig(Config{Services: []Service{s, deleted}}); err != nil {
		t.Fatal("deleted service's transport tombstone reserved its old DB slot", err)
	}
	rows := m.wlanRowsForCopyLocked(Config{Services: []Service{deleted}}, cweng.APStatus{ID: target, Radios: 1}, map[uint8]int{1: 4})
	for _, row := range rows[1] {
		if row.Service != "" {
			t.Fatal("deleted service was copied back into the DB", row)
		}
	}

	s.APBindings = nil
	s.SSID = "Renamed"
	got, err := m.saveService(s)
	if err != nil || requestedWLAN(got, target, 1) != 3 {
		t.Fatal("ordinary service edit erased copied binding", got, err)
	}
	got.APBindings = []ServiceAPBinding{}
	got, err = m.saveService(got)
	if err != nil || requestedWLAN(got, target, 1) != 0 {
		t.Fatal("explicit reset of copied bindings failed", got, err)
	}
}
