package admin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vendorHDAPExport(t *testing.T, roles [2]string, mutation string) []byte {
	t.Helper()
	schema := fmt.Sprintf(`CREATE TABLE Group_table(group_id INTEGER,name TEXT); INSERT INTO Group_table VALUES(0,'Example group');
CREATE TABLE ApEntryCfg_table(entry_id INTEGER,group_id INTEGER,mac TEXT,entry_name TEXT,model_id INTEGER,hardware_ver TEXT,ap_role TEXT,cap_id INTEGER,hdap_peer_id TEXT,led INTEGER,ap_trunk INTEGER,ap_mesh_switch INTEGER);
INSERT INTO ApEntryCfg_table VALUES(0,0,'02-00-00-00-00-21','Native_01',123,'1.0','%s',1,'3',1,0,0);
INSERT INTO ApEntryCfg_table VALUES(1,0,'02-00-00-00-00-11','Gateway',124,'1.0','cap_router',65535,NULL,0,0,0);
INSERT INTO ApEntryCfg_table VALUES(3,0,'02-00-00-00-00-23','Native_02',123,'1.0','%s',1,'',-1,-1,0);`, roles[0], roles[1])
	return vendorTestExportFiles(t, 2, map[string][]byte{"apmngr.db": vendorTestDatabase(t, schema+mutation)})
}

func TestVendorInventoryPreservesNativePeerZeroRolesAndBothOutputPaths(t *testing.T) {
	v, err := ConvertVendorBackup(vendorHDAPExport(t, [2]string{"re_router", "re_mesh2_router"}, ""), "", -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Inventory) != 3 || v.Inventory[0].PeerMAC != "02:00:00:00:00:23" || v.Inventory[2].PeerMAC != "02:00:00:00:00:21" || v.Inventory[1].PeerMAC != "" || !v.Inventory[0].Encapsulated || v.Inventory[2].Encapsulated || v.Report.Counts["hdap_entries"] != 2 {
		t.Fatal("NULL/empty/zero or per-entry roles were lost", v.Inventory, v.Report.Counts)
	}
	for _, table := range v.Report.Tables {
		if table.Table == "ApEntryCfg_table" {
			for _, key := range []string{"entry_id", "ap_role", "cap_id", "hdap_peer_id"} {
				if !hasString(table.Mapped, key) || hasString(table.Excluded, key) || hasString(table.Unknown, key) {
					t.Fatal("mapped identity reported as excluded/unknown", key, table)
				}
			}
		}
	}
	dir := filepath.Join(t.TempDir(), "converted")
	if err := v.WriteDirectory(dir); err != nil {
		t.Fatal(err)
	}
	started, se := meshRestoreManager(t, dir)
	target, te := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, target, "POST", "restore", v.Backup()); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, m := range []*Manager{started, target} {
		if len(m.APs()) != 3 || roamingRole(m.known[v.Inventory[0].MAC]) != 5 || roamingRole(m.known[v.Inventory[2].MAC]) != 6 || roamingRole(m.known[v.Inventory[1].MAC]) != 3 || !meshLocalSwitch(m.config, m.known[v.Inventory[1].MAC]) {
			t.Fatal("startup and HTTP restore disagree about roles or parent local switch", m.known, m.config.APProfiles)
		}
		for _, entry := range v.Inventory {
			ap := m.known[entry.MAC]
			if ap.EntryID != entry.EntryID || ap.Online || ap.MeshParent != entry.MeshParent || ap.ModelID != entry.ModelID || ap.HardwareVersion != entry.HardwareVersion {
				t.Fatal("converted identity changed", entry, ap)
			}
		}
		lo, hi := m.known[v.Inventory[0].MAC], m.known[v.Inventory[2].MAC]
		if lo.HDAPPeerID == nil || *lo.HDAPPeerID != 3 || hi.HDAPPeerID == nil || *hi.HDAPPeerID != 0 || lo.HDAPBaseID != 0 || hi.HDAPBaseID != 0 {
			t.Fatal("peer ID0 did not survive output", lo, hi)
		}
		for _, profile := range m.config.APProfiles {
			if profile.AP == lo.ID && profile.Name != "Native_01" || profile.AP == hi.ID && profile.Name != "Native_02" {
				t.Fatal("migration altered native stored names", profile)
			}
		}
		backup := hdapConfigurationBackup(t, m)
		if len(backup.APInventory) != 3 || len(backup.HDAPInventory) != 0 {
			t.Fatal("backup lost the ordinary CAP dependency", backup.APInventory)
		}
	}
	if len(se.APs()) != 0 || len(te.APs()) != 0 {
		t.Fatal("offline migration invented transports")
	}
	for _, name := range []string{"controller.json", "go-ac-configuration.json", "ap-identities.json", "known-aps.json", "conversion-report.json"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("output absent or not private", name, info, err)
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("output directory not private", info, err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "controller.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := v.WriteDirectory(dir); err == nil {
		t.Fatal("converter accepted an existing controller directory")
	}
	after, err := os.ReadFile(filepath.Join(dir, "controller.json"))
	if err != nil || string(before) != string(after) {
		t.Fatal("rejected output mutated an existing controller", err)
	}
}

func TestVendorHDAPFirstJoinReusesSourceIDsAndDoesNotReplayTemplate(t *testing.T) {
	v, err := ConvertVendorBackup(vendorHDAPExport(t, [2]string{"cap", "cap"}, ""), "", -1)
	if err != nil {
		t.Fatal(err)
	}
	m, e := testController(t)
	if w := callManagement(t, m, "POST", "restore", v.Backup()); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	m.config.Templates = append(m.config.Templates, APTemplate{ID: "later", ModelID: 123, Name: "LaterDefault", ApplyOnJoin: true})
	m.mu.Unlock()
	lo, hi := v.Inventory[0].MAC, v.Inventory[2].MAC
	_, upper := newDeferredAP(t, e, hdapJoinOptions(hi, lo, "", true))
	_, lower := newDeferredAP(t, e, hdapJoinOptions(lo, hi, "", true))
	if upper.EntryID != 3 || lower.EntryID != 0 || upper.HDAPPeerID == nil || *upper.HDAPPeerID != 0 {
		t.Fatal("first Join reallocated source identity", upper, lower)
	}
	cfg := m.snapshot()
	if hdapProfileForNameTest(t, cfg, lo).Name != "Native_01" || hdapProfileForNameTest(t, cfg, hi).Name != "Native_02" {
		t.Fatal("conversion was treated as new AP creation", cfg.APProfiles)
	}
}

func TestVendorInventoryRejectsUnresolvedOrAmbiguousReferences(t *testing.T) {
	for _, mutation := range []string{
		"UPDATE ApEntryCfg_table SET hdap_peer_id=9 WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET hdap_peer_id=65535 WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET hdap_peer_id=NULL WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET cap_id=9 WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET cap_id=65535 WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET entry_id=0 WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET mac='02-00-00-00-00-21' WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET ap_role=NULL WHERE entry_id=3;",
		"UPDATE ApEntryCfg_table SET ap_role='re_router',cap_id=3 WHERE entry_id=1;",
	} {
		t.Run(mutation, func(t *testing.T) {
			if _, err := ConvertVendorBackup(vendorHDAPExport(t, [2]string{"re_router", "re_mesh2_router"}, mutation), "", -1); err == nil {
				t.Fatal("ambiguous native inventory was silently converted")
			}
		})
	}
}

func TestVendorInventoryRoleMappingMatchesNativeGetter(t *testing.T) {
	roles := []string{"", "cap", "cap_xvr", "cap_router", "re_ap", "re_router", "re_mesh2_router", "sensor", "re_xvr", "vap", "unknown", "CAP"}
	want := []uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 2, 0, 0}
	var sql strings.Builder
	sql.WriteString(`CREATE TABLE Group_table(group_id INTEGER,name TEXT); INSERT INTO Group_table VALUES(0,'Example group');
CREATE TABLE ApEntryCfg_table(entry_id INTEGER,group_id INTEGER,mac TEXT,entry_name TEXT,model_id INTEGER,ap_role TEXT,cap_id INTEGER,hdap_peer_id INTEGER);`)
	for i, role := range roles {
		id := i
		if role == "sensor" {
			id = 50000
		}
		fmt.Fprintf(&sql, "INSERT INTO ApEntryCfg_table VALUES(%d,0,'02-00-00-00-01-%02x','Device',123,'%s',3,NULL);", id, i, role)
	}
	v, err := ConvertVendorBackup(vendorTestExportFiles(t, 2, map[string][]byte{"apmngr.db": vendorTestDatabase(t, sql.String())}), "", -1)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, m, "POST", "restore", v.Backup()); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	for i, expected := range want {
		mac := fmt.Sprintf("02:00:00:00:01:%02x", i)
		if got := roamingRole(m.known[mac]); got != expected {
			t.Fatal("native role changed during import", roles[i], got, expected)
		}
	}
}
