// Run from uacgo: go run ../tools/audit_hdap_backup.go
// Inspect paired offline inventory across the public backup/restore handlers.
// Uses temporary stores, httptest and unused ephemeral UDP sockets; never Run.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"time"
	"uacgo/admin"
	"uacgo/cweng"
)

func main() {
	dirs := []string{}
	defer func() {
		for _, dir := range dirs {
			_ = os.RemoveAll(dir)
		}
	}()
	makeController := func() (*admin.Manager, *cweng.Engine) {
		dir, err := os.MkdirTemp("", "hdap-backup-probe-")
		check(err)
		dirs = append(dirs, dir)
		e, err := cweng.NewEngine(0)
		check(err)
		m, err := admin.New(e, cweng.NewClientTable(), dir)
		check(err)
		return m, e
	}
	source, se := makeController()
	defer se.Close()
	entry := &cweng.APEntry{MAC: "02:00:00:00:00:b1", Model: "HDAPTest", ModelID: 123, HDAPPairReported: true, HDAPPeerMAC: "02:00:00:00:00:b3", HDAPDirection: 1, HDAPModel: true, ConnectionTime: time.Now()}
	check(source.UpsertPreparedAP(entry, func() error { return nil }, func(*cweng.APEntry, bool) error { return nil }))
	backup := httptest.NewRecorder()
	source.Handler().ServeHTTP(backup, httptest.NewRequest("GET", "http://localhost/api/backup", nil))
	if backup.Code != 200 {
		panic(fmt.Errorf("backup probe was rejected: HTTP %d", backup.Code))
	}
	target, te := makeController()
	defer te.Close()
	restored := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://localhost/api/restore", bytes.NewReader(backup.Body.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	target.Handler().ServeHTTP(restored, req)
	if restored.Code != 202 {
		panic(fmt.Errorf("restore probe was rejected: HTTP %d", restored.Code))
	}
	var wire struct {
		Config struct {
			Profiles []admin.APProfile `json:"ap_profiles"`
		} `json:"config"`
	}
	check(json.Unmarshal(backup.Body.Bytes(), &wire))
	paired := func(m *admin.Manager) bool {
		aps := m.APs()
		return len(aps) == 2 && !aps[0].Online && !aps[1].Online && aps[0].HDAPPeerID != nil && aps[1].HDAPPeerID != nil && *aps[0].HDAPPeerID == aps[1].EntryID && *aps[1].HDAPPeerID == aps[0].EntryID
	}
	re, err := cweng.NewEngine(0)
	check(err)
	defer re.Close()
	restarted, err := admin.New(re, cweng.NewClientTable(), dirs[len(dirs)-1])
	check(err)
	if !paired(target) || !paired(restarted) || len(te.APs()) != 0 || len(re.APs()) != 0 {
		panic("restore did not preserve two offline paired identities independently of sessions")
	}
	result := map[string]any{"backup_status": backup.Code, "restore_status": restored.Code, "source_inventory": len(source.APs()), "backup_profiles": len(wire.Config.Profiles), "fresh_restore_inventory": len(target.APs()), "fresh_restore_pair_links_valid": paired(target), "restart_inventory": len(restarted.APs()), "restart_pair_links_valid": paired(restarted), "restored_sessions": len(te.APs()), "restart_sessions": len(re.APs()), "scope": "Offline httptest controllers with unused ephemeral UDP ports; no Run, AP, network traffic or live instance used."}
	b, _ := json.Marshal(result)
	fmt.Println(string(b))
}
func check(err error) {
	if err != nil {
		panic(err)
	}
}
