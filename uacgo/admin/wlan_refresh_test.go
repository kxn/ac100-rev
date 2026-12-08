package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestWLANRefreshRemovalMatchesOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/wserv-refresh-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	// Native JSON names include default_vlan; decode it explicitly.
	var raw struct {
		Rows []struct {
			Band        int
			Ordinal     uint32
			VLAN        int
			Desired     int `json:"default_vlan"`
			Mask        uint16
			LookupError bool `json:"lookup_error"`
			Unbind      bool
		} `json:"removal"`
	}
	if err = json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Rows) != 192 {
		t.Fatal("native removal cases missing")
	}
	for _, r := range raw.Rows {
		got := !r.LookupError && nativeRefreshBindingInvalid(r.Band, r.Ordinal, r.VLAN, r.Desired, r.Mask)
		if got != r.Unbind {
			t.Fatal(r, got)
		}
	}
}

func refreshFixture(t *testing.T) (*Manager, string, string, string) {
	t.Helper()
	m, _ := meshRestoreManager(t, t.TempDir())
	root, child, leaf := "02:00:00:00:00:11", "02:00:00:00:00:13", "02:00:00:00:00:15"
	ap := creationWLANAP(root)
	ap.MeshDevice = true
	m.known[root] = ap
	ap.ID, ap.MAC, ap.MeshParent, ap.Encapsulated, ap.ProductType = child, child, root, true, 1
	m.known[child] = ap
	ap.ID, ap.MAC, ap.MeshParent, ap.Encapsulated, ap.ProductType = leaf, leaf, child, false, 0
	m.known[leaf] = ap
	mask := uint16(257)
	options := serviceOptions(Service{})
	options.VLAN = 20
	m.config.Services = []Service{
		{ID: "a", SSID: "Auto", Security: "open", Enabled: true, AutoBindFrequencies: &mask, Options: &options, APBindings: []ServiceAPBinding{{root, []ServiceRadioBinding{{1, 3, 20}, {2, 2, 20}}}}},
		{ID: "b", SSID: "Manual", Security: "open", Enabled: true, Radios: RadioList{1, 2}, APBindings: []ServiceAPBinding{{root, []ServiceRadioBinding{{1, 1, 10}, {2, 1, 10}}}}},
	}
	m.config.Templates = []APTemplate{{ID: "template", Name: "Default", ModelID: 123, ApplyOnJoin: true, WLANBindings: []TemplateWLANBinding{{"a", 1, 3, 20}, {"b", 1, 1, 10}}}}
	if err := m.copyAPWLANBindingsLocked(&m.config, m.known[root], m.known[child]); err != nil {
		t.Fatal(err)
	}
	if err := m.copyAPWLANBindingsLocked(&m.config, m.known[root], m.known[leaf]); err != nil {
		t.Fatal(err)
	}
	return m, root, child, leaf
}

func TestServiceAutoRefreshReassignsVLANSlotsAndSyncsDescendants(t *testing.T) {
	m, root, child, leaf := refreshFixture(t)
	s := m.config.Services[0]
	o := *s.Options
	o.VLAN = 30
	s.Options = &o
	saved, err := m.saveService(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.BindingRefreshPending) != 0 || requestedWLAN(saved, root, 1) != 2 {
		t.Fatal("changed VLAN kept the old slot instead of unbinding/rebinding", saved)
	}
	if ok, v := binding(saved, root, 1); !ok || v != 30 {
		t.Fatal("root VLAN not refreshed")
	}
	if requestedWLAN(saved, leaf, 1) != 2 {
		t.Fatal("descendant synced from intermediate role5 DB instead of the root")
	}
	if _, v := binding(saved, child, 1); v != 0 {
		t.Fatal("matching role5 common prefix lost its existing VLAN")
	}
	if r := m.config.Templates[0].WLANBindings; len(r) < 2 || r[1] != (TemplateWLANBinding{"a", 1, 2, 30}) {
		t.Fatal("model template omitted by root-role refresh", r)
	}
	mask := uint16(1)
	saved.AutoBindFrequencies = &mask
	saved, err = m.saveService(saved)
	if err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(saved, root, 2) != 0 || requestedWLAN(saved, child, 2) != 0 || requestedWLAN(saved, leaf, 2) != 0 {
		t.Fatal("old frequency binding survived refresh", saved)
	}
	if _, v := binding(saved, child, 1); v != 30 {
		t.Fatal("role5 service leaving shared prefix did not receive source VLAN")
	}
	saved.Enabled = false
	saved, err = m.saveService(saved)
	if err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(saved, root, 1) != 2 || requestedWLAN(saved, leaf, 1) != 2 || requestedWLAN(saved, child, 1) != 0 {
		t.Fatal("disabled service DB handling differed between ordinary and role5 nodes", saved)
	}
}

func TestServiceRefreshPreservesOldLegacyVLANUntilPlanningAndIsAtomic(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	ap := creationWLANAP("02:00:00:00:00:21")
	m.known[ap.ID] = ap
	mask := uint16(1)
	o := serviceOptions(Service{})
	o.VLAN = 20
	s := Service{ID: "s", SSID: "Service", Security: "open", Enabled: true, AutoBindFrequencies: &mask, Options: &o}
	m.config.Services = []Service{s}
	m.assignments = WLANAssignments{ap.ID: {"s": {1: 3}}}
	o2 := o
	o2.VLAN = 30
	s.Options = &o2
	before, _ := json.Marshal(m.config)
	path := m.path
	m.path = t.TempDir()
	if _, err := m.saveService(s); err == nil {
		t.Fatal("failed persistence succeeded")
	}
	m.path = path
	after, _ := json.Marshal(m.config)
	if string(before) != string(after) || m.assigned(ap.ID, "s", 1) != 3 {
		t.Fatal("failed refresh mutated old configuration/reservation")
	}
	saved, err := m.saveService(s)
	if err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(saved, ap.ID, 1) != 1 || m.assigned(ap.ID, "s", 1) != 0 {
		t.Fatal("old VLAN was read through the new default or stale logical slot was retained", saved)
	}
}

func TestPendingWLANRefreshSurvivesRestoreAndFreshStateCallbacks(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	root, child := "02:00:00:00:00:31", "02:00:00:00:00:33"
	m.known[root] = cweng.APStatus{ID: root, MAC: root, ModelID: 123, MeshDevice: true, InventoryOnly: true}
	m.known[child] = cweng.APStatus{ID: child, MAC: child, ModelID: 123, MeshDevice: true, Encapsulated: true, ProductType: 1, MeshParent: root, InventoryOnly: true}
	mask := uint16(1)
	o := serviceOptions(Service{})
	o.VLAN = 20
	s := Service{ID: "s", SSID: "Service", Security: "open", Enabled: true, AutoBindFrequencies: &mask, Options: &o, APBindings: []ServiceAPBinding{{root, []ServiceRadioBinding{{1, 3, 20}}}}}
	m.config.Services = []Service{s}
	m.config.APProfiles = []APProfile{{AP: root}, {AP: child}}
	m.config.Templates = []APTemplate{{ID: "t", Name: "Initial", ApplyOnJoin: true, ModelID: 123, WLANBindings: []TemplateWLANBinding{{"s", 1, 3, 20}}}}
	o2 := o
	o2.VLAN = 30
	s.Options = &o2
	if _, err := m.saveService(s); err != nil {
		t.Fatal(err)
	}
	if len(m.config.Services[0].BindingRefreshPending) != 3 {
		t.Fatal("missing AP/template/child pending targets", m.config.Services[0].BindingRefreshPending)
	}
	if requestedWLAN(m.config.Services[0], root, 1) != 3 {
		t.Fatal("unknown radio model guessed a replacement slot")
	}
	backup := hdapConfigurationBackup(t, m)
	restored, _ := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, restored, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	ap := creationWLANAP(root)
	ap.MeshDevice = true
	ap.State = "RUN"
	ap.Online = true
	ap.ConnectedAt = time.Now()
	restored.observeAPState(ap)
	if requestedWLAN(restored.config.Services[0], root, 1) != 1 || len(restored.config.Services[0].BindingRefreshPending) != 1 {
		t.Fatal("fresh source facts did not finish root and template work", restored.config.Services[0])
	}
	ap2 := creationWLANAP(child)
	ap2.MeshDevice, ap2.Encapsulated, ap2.ProductType, ap2.MeshParent = true, true, 1, root
	ap2.State = "RUN"
	ap2.Online = true
	ap2.MultiLinkSet = true
	ap2.MultiLink = 0 // Standby still receives logical DB synchronization.
	ap2.ConnectedAt = time.Now()
	if ap2.ConfigurationActive() {
		t.Fatal("fixture is not standby")
	}
	restored.observeAPState(ap2)
	if len(restored.config.Services[0].BindingRefreshPending) != 0 || requestedWLAN(restored.config.Services[0], child, 1) != 1 {
		t.Fatal("child state callback failed to finish sync")
	}
	before, _ := json.Marshal(restored.config.Services)
	stale := ap
	stale.ConnectedAt = ap.ConnectedAt.Add(-time.Second)
	restored.observeAPState(stale)
	after, _ := json.Marshal(restored.config.Services)
	if string(before) != string(after) {
		t.Fatal("stale callback modified refreshed DB")
	}
	restarted, _ := meshRestoreManager(t, filepath.Dir(restored.path))
	if len(restarted.config.Services[0].BindingRefreshPending) != 0 || requestedWLAN(restarted.config.Services[0], root, 1) != 1 {
		t.Fatal("completed refresh not durable")
	}
}

func TestPendingWLANSyncUsesCurrentParentAfterReconnect(t *testing.T) {
	m, root, child, _ := refreshFixture(t)
	old := m.known[child]
	old.Capabilities = nil
	m.known[child] = old
	s := m.config.Services[0]
	s.SSID = "Changed"
	if _, err := m.saveService(s); err != nil {
		t.Fatal(err)
	}
	newRoot := creationWLANAP("02:00:00:00:00:41")
	newRoot.MeshDevice = true
	m.known[newRoot.ID] = newRoot
	// New CAP has different DB rows, not merely a new session on the old CAP.
	cfg := m.config
	cfg.Services = append([]Service{}, cfg.Services...)
	for i := range cfg.Services {
		cfg.Services[i].APBindings = append(append([]ServiceAPBinding{}, cfg.Services[i].APBindings...), ServiceAPBinding{newRoot.ID, []ServiceRadioBinding{}})
	}
	cfg.Services[0].APBindings[len(cfg.Services[0].APBindings)-1].Radios = []ServiceRadioBinding{{1, 1, 99}, {2, 1, 99}}
	m.config = cfg
	fresh := creationWLANAP(child)
	fresh.MeshDevice, fresh.Encapsulated, fresh.ProductType, fresh.MeshParent = true, true, 1, newRoot.ID
	if err := m.registerAPJoin(fresh, false); err != nil {
		t.Fatal(err)
	}
	got := m.config.Services[0]
	if len(got.BindingRefreshPending) != 0 || requestedWLAN(got, child, 1) != 1 {
		t.Fatal("pending child sync used stale topology", root, got)
	}
	if _, v := binding(got, child, 1); v != 0 {
		t.Fatal("role5 common prefix not rebuilt for new parent")
	}
}

func TestPendingWLANMetadataDoesNotChangePolicyOrAllowMalformedJobs(t *testing.T) {
	m, root, _, _ := refreshFixture(t)
	cfg := m.snapshot()
	key, wireless, version := configurationDispatchKey(cfg), wirelessConfigKey(cfg), serviceVersion(cfg.Services[0], m.known[root], cfg)
	commitKey := configurationKey(cfg, m.known[root].ConnectedAt)
	cfg.Services[0].BindingRefreshPending = []WLANRefreshTarget{{AP: root, Kind: "refresh"}}
	cfg.Services[0].NativeWLAN = &NativeWLANState{MLOKnown: true, RestoredMulticast: true}
	if configurationDispatchKey(cfg) != key || wirelessConfigKey(cfg) != wireless || serviceVersion(cfg.Services[0], m.known[root], cfg) != version {
		t.Fatal("operational pending metadata invalidated RF/master policy")
	}
	if configurationKey(cfg, m.known[root].ConnectedAt) != commitKey {
		t.Fatal("pending metadata changed settled/upgrade identity")
	}
	cfg.Services[0].BindingRefreshPending = append(cfg.Services[0].BindingRefreshPending, cfg.Services[0].BindingRefreshPending[0])
	if validateConfig(cfg) == nil {
		t.Fatal("duplicate pending action accepted")
	}
	cfg.Services[0].BindingRefreshPending = []WLANRefreshTarget{{Template: "absent", Kind: "refresh"}}
	if validateConfig(cfg) == nil {
		t.Fatal("missing pending template accepted")
	}
	cfg.Services[0].BindingRefreshPending = []WLANRefreshTarget{{AP: root, Template: "template", Kind: "sync"}}
	if validateConfig(cfg) == nil {
		t.Fatal("ambiguous pending target accepted")
	}
	before, _ := json.Marshal(m.config.Services[0].APBindings)
	s := m.config.Services[0]
	generation := m.configurationGeneration
	if _, err := m.saveService(s); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(m.config.Services[0].APBindings)
	if !reflect.DeepEqual(before, after) || m.configurationGeneration != generation {
		t.Fatal("identical service save replayed bindings")
	}
	pruned := pruneRemovedAPConfig(cfg, map[string]bool{root: true})
	for _, svc := range pruned.Services {
		for _, p := range svc.BindingRefreshPending {
			if p.AP == root {
				t.Fatal("deleted AP retained refresh work")
			}
		}
	}
}

func TestPendingWLANRefreshUsesAcceptedSnapshotsAndRetriesFailedSave(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	id := "02:00:00:00:00:51"
	m.known[id] = cweng.APStatus{ID: id, ModelID: 123, InventoryOnly: true}
	mask := uint16(1)
	o := serviceOptions(Service{})
	o.VLAN = 20
	s := Service{ID: "s", SSID: "Service", Security: "open", Enabled: true, AutoBindFrequencies: &mask, Options: &o, APBindings: []ServiceAPBinding{{id, []ServiceRadioBinding{{1, 3, 20}}}}}
	m.config.Services = []Service{s}
	updated := o
	updated.VLAN = 30
	s.Options = &updated
	if _, err := m.saveService(s); err != nil {
		t.Fatal(err)
	}
	fresh := creationWLANAP(id)
	fresh.ConnectedAt = time.Now()
	fresh.State = "OFFLINE"
	m.mu.Lock()
	oldRevisions := m.apStateSnapshotLocked()
	m.nextAPStateRevisionLocked(id)
	m.mergeAPSnapshotLocked([]cweng.APStatus{fresh}, oldRevisions)
	if len(m.config.Services[0].BindingRefreshPending) != 1 || len(m.known[id].Capabilities) != 0 {
		m.mu.Unlock()
		t.Fatal("superseded snapshot supplied model facts")
	}
	path := m.path
	m.path = t.TempDir()
	m.mergeAPSnapshotLocked([]cweng.APStatus{fresh}, m.apStateSnapshotLocked())
	if len(m.config.Services[0].BindingRefreshPending) != 1 || requestedWLAN(m.config.Services[0], id, 1) != 3 {
		m.mu.Unlock()
		t.Fatal("failed callback save published refresh")
	}
	m.path = path
	// The facts were accepted even though persistence failed; a later poll
	// retries the durable intent without requiring another Join or epoch.
	m.mergeAPSnapshotLocked(nil, m.apStateSnapshotLocked())
	if len(m.config.Services[0].BindingRefreshPending) != 0 || requestedWLAN(m.config.Services[0], id, 1) != 1 {
		m.mu.Unlock()
		t.Fatal("accepted model facts were never retried")
	}
	m.mu.Unlock()
}

func TestWLANCAPListenerGatesMatchOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/wserv-callbacks-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Role      uint8
			CAP       int  `json:"cap"`
			NullEntry bool `json:"null_entry"`
			Fault     string
			Copy      bool
		} `json:"callbacks"`
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 164 {
		t.Fatal("native callback evidence missing", err)
	}
	for _, row := range evidence.Rows {
		copy := !row.NullEntry && nativeWLANChildRole(row.Role) && row.CAP != -1 && row.Fault != "allocation"
		if copy != row.Copy {
			t.Fatal(row, copy)
		}
	}
}

func TestWLANCAPChangeUsesDirectParentAndPreservesOrdinaryReconnect(t *testing.T) {
	m, root, child, leaf := refreshFixture(t)
	// Make the immediate RE's logical DB distinct from the root's DB.
	setAPWLANRows(&m.config, child, map[uint8][]wlanCopySlot{1: {{"b", 0}, {"a", 111}}, 2: {}})
	old := m.known[leaf]
	old.MeshParent = root
	m.known[leaf] = old
	ap := old
	ap.MeshParent = child
	ap.MultiLinkSet, ap.MultiLink = true, 0
	m.observeAPState(ap)
	if requestedWLAN(m.config.Services[0], leaf, 1) != 2 {
		t.Fatal("CAP callback used the global root instead of the direct parent")
	}
	if _, vlan := binding(m.config.Services[0], leaf, 1); vlan != 111 {
		t.Fatal("CAP callback lost the direct parent's VLAN", vlan)
	}
	setAPWLANRows(&m.config, leaf, map[uint8][]wlanCopySlot{1: {{}, {}, {"a", 222}}, 2: {}})
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Second)
	m.observeAPState(ap)
	if requestedWLAN(m.config.Services[0], leaf, 1) != 3 {
		t.Fatal("ordinary reconnect replayed the CAP change callback")
	}
	if len(m.config.Services[0].BindingRefreshPending) != 0 || len(m.wlanCAPEvents) != 0 {
		t.Fatal("completed CAP callback left pending work")
	}
}

func TestWLANCAPChangeFailedSaveRetriesWithoutNewParentEvent(t *testing.T) {
	m, root, _, leaf := refreshFixture(t)
	setAPWLANRows(&m.config, leaf, map[uint8][]wlanCopySlot{1: {{}, {"a", 111}}, 2: {}})
	ap := m.known[leaf]
	ap.MeshParent = root
	path := m.path
	m.path = t.TempDir() // atomic rename onto a directory must fail.
	m.observeAPState(ap)
	if requestedWLAN(m.config.Services[0], leaf, 1) != 2 || !m.wlanCAPEvents[leaf] {
		t.Fatal("failed callback save published partial rows or lost the event")
	}
	m.path = path
	m.mu.Lock()
	m.mergeAPSnapshotLocked(nil, m.apStateSnapshotLocked())
	m.mu.Unlock()
	if requestedWLAN(m.config.Services[0], leaf, 1) != 3 || len(m.wlanCAPEvents) != 0 {
		t.Fatal("identical accepted facts did not retry the failed CAP write")
	}
	restarted, _ := meshRestoreManager(t, filepath.Dir(path))
	if requestedWLAN(restarted.config.Services[0], leaf, 1) != 3 {
		t.Fatal("retried CAP rows were not durable")
	}
}

func TestWLANCAPChangePendingSurvivesRestoreAndAcceptsRoleZeroSource(t *testing.T) {
	m, _, _, leaf := refreshFixture(t)
	newParent := "02:00:00:00:00:71"
	m.known[newParent] = cweng.APStatus{ID: newParent, ModelID: 123, InventoryOnly: true}
	setAPWLANRows(&m.config, newParent, map[uint8][]wlanCopySlot{1: {{}, {"a", 333}}, 2: {}})
	ap := m.known[leaf]
	ap.MeshParent = newParent
	m.observeAPState(ap)
	if len(m.config.Services[0].BindingRefreshPending) != 1 || m.config.Services[0].BindingRefreshPending[0].Kind != "parent" {
		t.Fatal("unknown parent capabilities did not persist a direct-parent callback")
	}
	backup := hdapConfigurationBackup(t, m)
	restored, _ := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, restored, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	parent := creationWLANAP(newParent)
	if roamingRole(parent) != 0 {
		t.Fatal("source must exercise the role0/global-sync distinction")
	}
	restored.observeAPState(parent)
	restored.observeAPState(ap)
	if requestedWLAN(restored.config.Services[0], leaf, 1) != 2 || len(restored.config.Services[0].BindingRefreshPending) != 0 {
		t.Fatal("restored direct-parent callback was dropped by root-role filtering")
	}
	if _, v := binding(restored.config.Services[0], leaf, 1); v != 333 {
		t.Fatal("restored parent VLAN missing", v)
	}
}

func TestWLANCAPChangeRejectsSupersededSnapshotsAndRunsAtJoin(t *testing.T) {
	m, root, _, leaf := refreshFixture(t)
	setAPWLANRows(&m.config, leaf, map[uint8][]wlanCopySlot{1: {{}, {"a", 111}}, 2: {}})
	ap := m.known[leaf]
	ap.MeshParent = root
	m.mu.Lock()
	stale := m.apStateSnapshotLocked()
	m.nextAPStateRevisionLocked(leaf)
	m.mergeAPSnapshotLocked([]cweng.APStatus{ap}, stale)
	m.mu.Unlock()
	if requestedWLAN(m.config.Services[0], leaf, 1) != 2 || len(m.wlanCAPEvents) != 0 {
		t.Fatal("rejected snapshot created a CAP event")
	}
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(m.config.Services[0], leaf, 1) != 3 || m.known[leaf].MeshParent == root {
		t.Fatal("Join did not apply accepted CAP facts before the state callback")
	}
	version := m.config.Version
	m.observeAPState(ap)
	if m.config.Version != version {
		t.Fatal("the state publication following Join replayed an identical DB write")
	}
}

func TestWLANCAPRestoreDiscardsUnwrittenEventsOnlyAfterSuccess(t *testing.T) {
	m, root, _, leaf := refreshFixture(t)
	setAPWLANRows(&m.config, leaf, map[uint8][]wlanCopySlot{1: {{}, {"a", 111}}, 2: {}})
	ap := m.known[leaf]
	ap.MeshParent = root
	path := m.path
	m.path = t.TempDir()
	m.observeAPState(ap)
	if !m.wlanCAPEvents[leaf] {
		t.Fatal("fixture did not retain the failed CAP event")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.restoreConfigurationLocked(m.config, nil); err == nil || !m.wlanCAPEvents[leaf] {
		t.Fatal("failed restore discarded the pending accepted event")
	}
	m.path = path
	if err := m.restoreConfigurationLocked(m.config, nil); err != nil {
		t.Fatal(err)
	}
	if len(m.wlanCAPEvents) != 0 {
		t.Fatal("old unwritten events survived an explicit configuration restore")
	}
	m.mergeAPSnapshotLocked(nil, m.apStateSnapshotLocked())
	if requestedWLAN(m.config.Services[0], leaf, 1) != 2 {
		t.Fatal("post-restore poll replayed an event from the replaced configuration")
	}
}
