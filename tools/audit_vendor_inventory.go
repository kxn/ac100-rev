// Run from uacgo: go run ../tools/audit_vendor_inventory.go -directory <acconvert-output>
// Inspect an offline CLI result through startup and HTTP restore. Work on
// private temporary copies; never Run an Engine or send an AP packet.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"uacgo/admin"
	"uacgo/cweng"
)

func main() {
	dir := flag.String("directory", "", "private acconvert output directory")
	flag.Parse()
	if *dir == "" {
		panic("-directory required")
	}
	b, err := os.ReadFile(filepath.Join(*dir, "go-ac-configuration.json"))
	must(err)
	var backup admin.ConfigurationBackup
	must(json.Unmarshal(b, &backup))
	if len(backup.APInventory) == 0 {
		panic("CLI result has no AP inventory")
	}
	tmp, err := os.MkdirTemp("", "vendor-inventory-audit-")
	must(err)
	defer os.RemoveAll(tmp)
	startup, target := filepath.Join(tmp, "startup"), filepath.Join(tmp, "http")
	must(os.Mkdir(startup, 0700))
	must(os.Mkdir(target, 0700))
	for _, name := range []string{"controller.json", "ap-identities.json", "known-aps.json", "apdb-nego.json"} {
		value, err := os.ReadFile(filepath.Join(*dir, name))
		if name == "apdb-nego.json" && os.IsNotExist(err) {
			continue
		}
		must(err)
		must(os.WriteFile(filepath.Join(startup, name), value, 0600))
	}
	se, err := cweng.NewEngine(0)
	must(err)
	defer se.Close()
	sm, err := admin.New(se, cweng.NewClientTable(), startup)
	must(err)
	te, err := cweng.NewEngine(0)
	must(err)
	defer te.Close()
	tm, err := admin.New(te, cweng.NewClientTable(), target)
	must(err)
	r := httptest.NewRequest("POST", "http://localhost/api/restore", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	tm.Handler().ServeHTTP(w, r)
	if w.Code != 202 {
		panic(fmt.Sprintf("HTTP restore failed: %d", w.Code))
	}
	ids := map[string]uint32{}
	paired := 0
	for _, entry := range backup.APInventory {
		ids[entry.MAC] = entry.EntryID
		if entry.PeerMAC != "" {
			paired++
		}
	}
	for _, m := range []*admin.Manager{sm, tm} {
		aps := m.APs()
		if len(aps) != len(backup.APInventory) {
			panic("inventory count differs")
		}
		observed := map[string]cweng.APStatus{}
		for _, ap := range aps {
			observed[ap.ID] = ap
		}
		for _, entry := range backup.APInventory {
			ap, ok := observed[entry.MAC]
			if !ok || ap.EntryID != entry.EntryID || ap.ModelID != entry.ModelID || ap.HardwareVersion != entry.HardwareVersion || ap.ProductType != entry.ProductType || ap.MeshDevice != entry.MeshDevice || ap.MeshParent != entry.MeshParent || ap.Encapsulated != entry.Encapsulated {
				panic("identity, model or ancestry differs")
			}
			if ap.Online || ap.State != "OFFLINE" || !ap.InventoryOnly || len(ap.GeneralCapabilities) != 0 {
				panic("import invented liveness or capabilities")
			}
			if entry.PeerMAC == "" && ap.HDAPPeerID != nil || entry.PeerMAC != "" && (ap.HDAPPeerID == nil || *ap.HDAPPeerID != ids[entry.PeerMAC]) {
				panic("pair association differs")
			}
		}
	}
	if len(se.APs()) != 0 || len(te.APs()) != 0 {
		panic("import invented sessions")
	}
	result := map[string]any{"source_inventory": len(backup.APInventory), "startup_inventory": len(sm.APs()), "http_restore_inventory": len(tm.APs()), "hdap_entries": paired, "http_status": w.Code, "identity_model_ancestry_preserved": true, "peer_ids_preserved": true, "startup_sessions": len(se.APs()), "http_sessions": len(te.APs()), "capability_reports_fabricated": false, "scope": "Read existing CLI result, then temporary copies and httptest only; no Engine.Run, AP traffic or live state changes. Physical HDAP validation is outside this probe; source composition is recorded in hdap_entries."}
	out, _ := json.Marshal(result)
	fmt.Println(string(out))
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
