package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	b, _ := json.Marshal(backup.HDAPInventory)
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
	if liveRow.ID != ordinary.EntryID || !liveRow.Connection.Equal(ordinary.ConnectedAt) || lowRow.ID == ordinary.EntryID || highRow.ID == ordinary.EntryID || lowRow.ID == highRow.ID || highRow.ID != backup.HDAPInventory[1].EntryID || *lowRow.HDAP.HDAPPeerID != highRow.ID || *highRow.HDAP.HDAPPeerID != lowRow.ID || lowRow.HDAP.HDAPBaseID != lowRow.ID || highRow.HDAP.HDAPBaseID != lowRow.ID {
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
			backup.HDAPInventory = append([]HDAPInventoryEntry(nil), original.HDAPInventory...)
			switch damage {
			case "missing_peer":
				backup.HDAPInventory = backup.HDAPInventory[:1]
			case "asymmetric":
				backup.HDAPInventory[1].PeerMAC = "02:00:00:00:00:ff"
			case "duplicate_id":
				backup.HDAPInventory[1].EntryID = backup.HDAPInventory[0].EntryID
			case "multicast":
				backup.HDAPInventory[0].MAC = "01:00:00:00:00:91"
			case "invalid_role":
				backup.HDAPInventory[0].ProductType = 4
			case "existing_ordinary":
				if err := target.UpsertAP(&cweng.APEntry{MAC: backup.HDAPInventory[0].MAC}, nil); err != nil {
					t.Fatal(err)
				}
			case "existing_pair_other_model":
				entry := &cweng.APEntry{MAC: backup.HDAPInventory[0].MAC, HDAPPeerMAC: backup.HDAPInventory[1].MAC, HDAPPairReported: true, HDAPModel: true, HDAPDirection: 1, ModelID: 124}
				if err := target.UpsertPreparedAP(entry, func() error { return nil }, func(*cweng.APEntry, bool) error { return nil }); err != nil {
					t.Fatal(err)
				}
			case "invalid_config":
				backup.Config.Radios = []RadioSetting{{AP: backup.HDAPInventory[0].MAC, Radio: 0}}
			}
			var payload any = backup
			if damage == "unknown_field" {
				b, _ := json.Marshal(backup)
				var v map[string]any
				_ = json.Unmarshal(b, &v)
				v["hdap_inventory"].([]any)[0].(map[string]any)["online"] = true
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
	backup.HDAPInventory[0].ModelID++
	target, e := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if target.known[low].MeshParent != "02:00:00:00:10:01" || target.known[high].MeshParent != "02:00:00:00:10:03" || roamingRole(target.known[low]) != 5 || roamingRole(target.known[high]) != 5 || target.identities[low].Model == target.identities[high].Model || len(e.APs()) != 0 {
		t.Fatal("restore flattened independent role/model observations", target.known)
	}
	if len(hdapConfigurationBackup(t, target).HDAPInventory) != 2 {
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
	legacy.HDAPInventory = nil
	if w := callManagement(t, restored, "POST", "restore", legacy); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(restored.identities) != 2 || len(restored.APs()) != 2 {
		t.Fatal("legacy configuration-only import deleted paired inventory")
	}
}
