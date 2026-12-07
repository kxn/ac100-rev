package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func hdapConfigurationBackup(t *testing.T, m *Manager) ConfigurationBackup {
	t.Helper()
	w := callManagement(t, m, "GET", "backup", nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var backup ConfigurationBackup
	if err := json.Unmarshal(w.Body.Bytes(), &backup); err != nil {
		t.Fatal(err)
	}
	return backup
}

type restoreJoinGate struct {
	*Manager
	arrived chan time.Time
	resume  <-chan struct{}
}

func (g *restoreJoinGate) UpsertPreparedAP(ap *cweng.APEntry, prepare func() error, initialize func(*cweng.APEntry, bool) error) error {
	g.arrived <- ap.ConnectionTime
	<-g.resume
	return g.Manager.UpsertPreparedAP(ap, prepare, initialize)
}

func TestAPInventoryRestoreDuringPendingJoinDoesNotHideTheRealSession(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	backup := hdapConfigurationBackup(t, source)
	m, e := meshRestoreManager(t, t.TempDir())
	e.Register(3, 1, "test-join", func(_ *cweng.Ctx, _, rsp *capwap.ParsedPacket) bool {
		rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
		return true
	})
	resume := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(release)
	gate := &restoreJoinGate{Manager: m, arrived: make(chan time.Time, 1), resume: resume}
	e.UseStore(gate)
	go e.Run()
	joined := make(chan cweng.APStatus, 1)
	go func() {
		defer close(joined)
		_, ap := newDeferredAP(t, e, hdapJoinOptions(low, high, "", true))
		joined <- ap
	}()
	var connection time.Time
	select {
	case connection = <-gate.arrived:
	case <-time.After(time.Second):
		t.Fatal("AP did not reach registration gate")
	}
	if w := callManagement(t, m, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	imported := m.known[low]
	m.mu.Unlock()
	if !imported.InventoryOnly || !imported.ConnectedAt.After(connection) {
		t.Fatal("test did not put import between connection and registration", imported)
	}
	release()
	select {
	case ap := <-joined:
		if !ap.Online || !ap.ConnectedAt.Equal(connection) {
			t.Fatal("pending Join did not reach RUN", ap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending Join did not resume")
	}
	_ = m.APs()
	m.mu.Lock()
	actual, peer := m.known[low], m.known[high]
	m.mu.Unlock()
	if !actual.Online || actual.InventoryOnly || !actual.ConnectedAt.Equal(connection) || peer.Online || !peer.InventoryOnly {
		t.Fatal("import timestamp suppressed real callbacks/polling or activated the peer", actual, peer)
	}
}

func TestHDAPBackupFreshRestorePreservesPairAndSkipsCreationTemplateOnJoin(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	if w := callManagement(t, source, "POST", "aps/"+low+"/label", map[string]string{"name": "Migrated"}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	source.mu.Lock()
	ap := source.known[low]
	ap.Online, ap.State, ap.Address, ap.LocalIP, ap.Serial = true, "RUN", "192.0.2.1:1234", "192.0.2.1", "not-persistent"
	ap.LastSeen = time.Now()
	source.known[low] = ap
	source.mu.Unlock()
	backup := hdapConfigurationBackup(t, source)
	b, _ := json.Marshal(backup.APInventory)
	for _, forbidden := range []string{"online", "connected_at", "last_seen", "192.0.2.1", "not-persistent"} {
		if strings.Contains(string(b), forbidden) {
			t.Fatal("backup copied runtime state", string(b))
		}
	}
	target, e := testController(t)
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	aps := target.APs()
	if len(aps) != 2 || len(e.APs()) != 0 || aps[0].Online || aps[1].Online || aps[0].HDAPPeerID == nil || *aps[0].HDAPPeerID != aps[1].EntryID || *aps[1].HDAPPeerID != aps[0].EntryID || aps[0].Name != "Migrated_01" || aps[1].Name != "Migrated_02" {
		t.Fatal("fresh restore lost pair/configuration or invented sessions", aps)
	}
	if w := callManagement(t, target, "POST", "aps/"+high+"/label", map[string]string{"name": "Restored_02"}); w.Code != 200 {
		t.Fatal("restored association could not propagate names", w.Code, w.Body.String())
	}
	// A subsequent real Join is an existing DB entry, even though this
	// controller has never observed a session for either half before.
	target.mu.Lock()
	target.config.Templates = []APTemplate{{ID: "changed", ModelID: 123, Name: "DoNotApply", ApplyOnJoin: true}}
	target.mu.Unlock()
	_, first := newDeferredAP(t, e, hdapJoinOptions(high, low, "", true))
	_, second := newDeferredAP(t, e, hdapJoinOptions(low, high, "", true))
	if first.EntryID != aps[1].EntryID || second.EntryID != aps[0].EntryID || first.HDAPPeerID == nil || *first.HDAPPeerID != second.EntryID {
		t.Fatal("post-restore Join changed identity", first, second)
	}
	cfg := target.snapshot()
	if hdapProfileForNameTest(t, cfg, low).Name != "Restored_01" || hdapProfileForNameTest(t, cfg, high).Name != "Restored_02" {
		t.Fatal("restored AP replayed creation defaults", cfg.APProfiles)
	}
	e.Close()
	restarted, re := meshRestoreManager(t, filepath.Dir(target.path))
	if len(restarted.APs()) != 2 || len(re.APs()) != 0 || restarted.known[high].Online {
		t.Fatal("restart did not preserve offline pair", restarted.known)
	}
}

func TestHDAPRestoreRemapsOnlyCollidingIDsAndRetainsExistingLiveSession(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	backup := hdapConfigurationBackup(t, source)
	target, e := testController(t)
	_, ordinary := newDeferredAP(t, e)
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	target.inventoryMu.Lock()
	lowRow, highRow, liveRow := target.identities[low], target.identities[high], target.identities[ordinary.ID]
	target.inventoryMu.Unlock()
	if liveRow.ID != ordinary.EntryID || !liveRow.Connection.Equal(ordinary.ConnectedAt) || lowRow.ID == ordinary.EntryID || highRow.ID == ordinary.EntryID || lowRow.ID == highRow.ID || highRow.ID != backup.APInventory[1].EntryID || *lowRow.HDAP.HDAPPeerID != highRow.ID || *highRow.HDAP.HDAPPeerID != lowRow.ID || lowRow.HDAP.HDAPBaseID != lowRow.ID || highRow.HDAP.HDAPBaseID != lowRow.ID {
		t.Fatal("identity collision remapping broke existing transport or pair", lowRow, highRow, liveRow)
	}
	_, joined := newDeferredAP(t, e, hdapJoinOptions(low, high, "", true))
	// Re-import the original source IDs, which now differ from local IDs.
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	live := e.APs()
	if len(live) != 2 {
		t.Fatal("repeat restore lost an existing transport", live)
	}
	for _, ap := range live {
		if ap.ID == ordinary.ID && (ap.EntryID != ordinary.EntryID || !ap.ConnectedAt.Equal(ordinary.ConnectedAt) || !ap.Online) {
			t.Fatal("repeat restore changed unrelated live AP", ap, ordinary)
		}
		if ap.ID == joined.ID && (ap.EntryID != joined.EntryID || !ap.ConnectedAt.Equal(joined.ConnectedAt) || !ap.Online) {
			t.Fatal("repeat restore rewrote a live paired session", ap, joined)
		}
	}
	target.inventoryMu.Lock()
	row := target.identities[low]
	target.inventoryMu.Unlock()
	if row.ID != joined.EntryID || !row.Connection.Equal(joined.ConnectedAt) {
		t.Fatal("repeat restore rewrote durable session generation", row, joined)
	}
}

func TestHDAPRestoreRejectsMalformedOrConflictingInventoryBeforeWriting(t *testing.T) {
	source, _, _ := offlineHDAPNameFixture(t)
	original := hdapConfigurationBackup(t, source)
	for _, damage := range []string{"missing_peer", "asymmetric", "duplicate_id", "multicast", "invalid_role", "unknown_field", "existing_ordinary", "existing_pair_other_model", "invalid_config"} {
		t.Run(damage, func(t *testing.T) {
			target, _ := meshRestoreManager(t, t.TempDir())
			backup := original
			backup.APInventory = append([]APInventoryEntry(nil), original.APInventory...)
			switch damage {
			case "missing_peer":
				backup.APInventory = backup.APInventory[:1]
			case "asymmetric":
				backup.APInventory[1].PeerMAC = "02:00:00:00:00:ff"
			case "duplicate_id":
				backup.APInventory[1].EntryID = backup.APInventory[0].EntryID
			case "multicast":
				backup.APInventory[0].MAC = "01:00:00:00:00:91"
			case "invalid_role":
				backup.APInventory[0].ProductType = 4
			case "existing_ordinary":
				if err := target.UpsertAP(&cweng.APEntry{MAC: backup.APInventory[0].MAC}, nil); err != nil {
					t.Fatal(err)
				}
			case "existing_pair_other_model":
				entry := &cweng.APEntry{MAC: backup.APInventory[0].MAC, HDAPPeerMAC: backup.APInventory[1].MAC, HDAPPairReported: true, HDAPModel: true, HDAPDirection: 1, ModelID: 124}
				if err := target.UpsertPreparedAP(entry, func() error { return nil }, func(*cweng.APEntry, bool) error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "invalid_config":
				backup.Config.Radios = []RadioSetting{{AP: backup.APInventory[0].MAC, Radio: 0}}
			}
			var payload any = backup
			if damage == "unknown_field" {
				b, _ := json.Marshal(backup)
				var v map[string]any
				_ = json.Unmarshal(b, &v)
				v["ap_inventory"].([]any)[0].(map[string]any)["online"] = true
				payload = v
			}
			before, _ := json.Marshal(target.config)
			identityBefore, _ := json.Marshal(target.identities)
			w := callManagement(t, target, "POST", "restore", payload)
			if w.Code != 400 {
				t.Fatal("invalid restore accepted", w.Code, w.Body.String())
			}
			after, _ := json.Marshal(target.config)
			identityAfter, _ := json.Marshal(target.identities)
			if string(before) != string(after) || string(identityBefore) != string(identityAfter) {
				t.Fatal("invalid restore changed configuration/identity")
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(target.path), configurationRestoreFile)); !os.IsNotExist(err) {
				t.Fatal("invalid restore wrote a commit intent", err)
			}
		})
	}
}

func TestHDAPBackupPreservesIndependentRoleMetadataAfterOneHalfReparents(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	source.mu.Lock()
	for mac, parent := range map[string]string{low: "02:00:00:00:10:01", high: "02:00:00:00:10:03"} {
		ap := source.known[mac]
		ap.MeshDevice, ap.ProductType, ap.Encapsulated, ap.MeshParent = true, 1, true, parent
		source.known[mac] = ap
	}
	source.mu.Unlock()
	backup := hdapConfigurationBackup(t, source)
	// The persisted per-entry model may also have changed on just one
	// connection. Original SQLite restore reads it separately for each row.
	backup.APInventory[0].ModelID++
	target, e := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if target.known[low].MeshParent != "02:00:00:00:10:01" || target.known[high].MeshParent != "02:00:00:00:10:03" || roamingRole(target.known[low]) != 5 || roamingRole(target.known[high]) != 5 || target.identities[low].Model == target.identities[high].Model || len(e.APs()) != 0 {
		t.Fatal("restore flattened independent role/model observations", target.known)
	}
	if len(hdapConfigurationBackup(t, target).APInventory) != 2 {
		t.Fatal("independent metadata could not be exported again")
	}
}

func TestHDAPRestoreInterruptedFanoutBlocksMutationsAndRecoversBeforeStartup(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	backup := hdapConfigurationBackup(t, source)
	dir := t.TempDir()
	target, e := meshRestoreManager(t, dir)
	// Refuse the second write after the complete durable intent and the
	// first identity image exist. No permission assumptions (tests run root).
	blocked := filepath.Join(dir, "known-aps.json")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(target.config)
	w := callManagement(t, target, "POST", "restore", backup)
	if w.Code != 400 {
		t.Fatal("write failure hidden", w.Code, w.Body.String())
	}
	after, _ := json.Marshal(target.config)
	if string(before) != string(after) || len(target.identities) != 0 || len(e.APs()) != 0 {
		t.Fatal("incomplete restore published partial runtime state")
	}
	if err := target.UpsertAP(&cweng.APEntry{MAC: "02:00:00:00:00:ee"}, nil); err == nil {
		t.Fatal("registration overwrote a pending restore")
	}
	target.inventoryMu.Lock()
	target.mu.Lock()
	err := target.saveManagement(target.config)
	masterErr := target.persistMeshMasterSwitchLocked(&meshRuntimePlan{cfg: Config{Mesh: &MeshConfig{Enabled: true}}, master: meshMasterSnapshot{Role: 2}, ap: cweng.APStatus{ID: "02:00:00:00:00:ef"}})
	removeErr := target.forgetMeshAPLocked(source.known[low])
	target.mu.Unlock()
	target.inventoryMu.Unlock()
	if err == nil || masterErr == nil || removeErr == nil {
		t.Fatal("configuration save, master callback or deletion bypassed pending restore", err, masterErr, removeErr)
	}
	e.Close()
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	recovered, re := meshRestoreManager(t, dir)
	if len(recovered.identities) != 2 || len(recovered.APs()) != 2 || len(re.APs()) != 0 || recovered.known[low].Online || *recovered.known[low].HDAPPeerID != recovered.identities[high].ID || len(recovered.config.APProfiles) != 2 {
		t.Fatal("startup loaded mixed restore generations", recovered.identities, recovered.known)
	}
	if _, err := os.Stat(filepath.Join(dir, configurationRestoreFile)); !os.IsNotExist(err) {
		t.Fatal("successful recovery retained journal", err)
	}
}

func TestHDAPRestoreUsesNewInventoryGenerationAndLegacyBackupKeepsPair(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	backup := hdapConfigurationBackup(t, source)
	dir := t.TempDir()
	target, e := meshRestoreManager(t, dir)
	cutoff := time.Now().Add(time.Hour)
	target.apRemovals[low], target.apRemovals[high] = cutoff, cutoff
	if err := atomicJSON(target.apRemovalsPath(), target.apRemovals); err != nil {
		t.Fatal(err)
	}
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, id := range []string{low, high} {
		if !target.identities[id].Connection.After(cutoff) || !target.known[id].ConnectedAt.After(cutoff) {
			t.Fatal("explicit restore reused a deleted generation", target.identities[id])
		}
	}
	e.Close()
	restored, _ := meshRestoreManager(t, dir)
	legacy := backup
	legacy.APInventory = nil
	if w := callManagement(t, restored, "POST", "restore", legacy); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(restored.identities) != 2 || len(restored.APs()) != 2 {
		t.Fatal("legacy configuration-only import deleted paired inventory")
	}
}

func TestAPInventoryLegacyPairFormatAndCapabilityKnowledgeOnRealJoin(t *testing.T) {
	source, low, high := offlineHDAPNameFixture(t)
	backup := hdapConfigurationBackup(t, source)
	legacy := backup
	legacy.HDAPInventory, legacy.APInventory = backup.APInventory, nil
	m, e := testController(t)
	if w := callManagement(t, m, "POST", "restore", legacy); w.Code != 202 {
		t.Fatal("paired-only schema1 is no longer supported", w.Code, w.Body.String())
	}
	m.mu.Lock()
	imported := m.known[low]
	m.mu.Unlock()
	if !imported.InventoryOnly || imported.HasCapability(92) || imported.ConfigurationActive() {
		t.Fatal("identity import invented capability or liveness evidence", imported)
	}
	profile := hdapProfileForNameTest(t, m.snapshot(), low)
	profile.Options.RFMode = &APRFMode{Enabled: true, ID: 1}
	if w := callManagement(t, m, "POST", "aps/"+low+"/settings", profile); w.Code != 202 {
		t.Fatal("unknown capabilities were treated as an explicit denial", w.Code, w.Body.String())
	}
	_, joined := newDeferredAP(t, e, hdapJoinOptions(low, high, "", true))
	if joined.InventoryOnly || joined.HasCapability(92) {
		t.Fatal("test AP did not replace the identity-only snapshot", joined)
	}
	if w := callManagement(t, m, "POST", "aps/"+low+"/settings", profile); w.Code != 400 {
		t.Fatal("real AP capability denial was bypassed after import", w.Code, w.Body.String())
	}
	for _, damage := range []string{"both_inventories", "unpaired_legacy"} {
		t.Run(damage, func(t *testing.T) {
			bad := legacy
			bad.HDAPInventory = append([]HDAPInventoryEntry(nil), legacy.HDAPInventory...)
			if damage == "both_inventories" {
				bad.APInventory = backup.APInventory
			} else {
				bad.HDAPInventory[0].PeerMAC = ""
			}
			if w := callManagement(t, m, "POST", "restore", bad); w.Code != 400 {
				t.Fatal("ambiguous legacy inventory accepted", w.Code, w.Body.String())
			}
		})
	}
}

func TestAPInventoryRestoreRejectsCycleThroughExistingParent(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	low, high := "02:00:00:00:00:51", "02:00:00:00:00:53"
	if err := m.UpsertAP(&cweng.APEntry{MAC: high, MeshDevice: true, MeshParent: low}, nil); err != nil {
		t.Fatal(err)
	}
	backup := ConfigurationBackup{Format: "go-ac-configuration", Schema: 1, Config: m.snapshot(), APInventory: []APInventoryEntry{{MAC: low, EntryID: 3, MeshDevice: true, MeshParent: high}}}
	if w := callManagement(t, m, "POST", "restore", backup); w.Code != 400 {
		t.Fatal("partial restore created a parent cycle", w.Code, w.Body.String())
	}
	if len(m.identities) != 1 || len(m.APs()) != 1 {
		t.Fatal("rejected merged topology published a partial inventory", m.identities)
	}
}
