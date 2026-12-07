package admin

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func offlineHDAPNameFixture(t *testing.T) (*Manager, string, string) {
	t.Helper()
	m, _ := meshRestoreManager(t, t.TempDir())
	low, high := "02:00:00:00:00:91", "02:00:00:00:00:93"
	ap := &cweng.APEntry{MAC: low, Model: "HDAPTest", ModelID: 123, HDAPPairReported: true, HDAPPeerMAC: high, HDAPDirection: 1, HDAPModel: true, ConnectionTime: time.Now()}
	if err := m.UpsertPreparedAP(ap, func() error { return nil }, func(entry *cweng.APEntry, first bool) error {
		return m.registerAPJoin(entry.OfflineStatus(), first)
	}); err != nil {
		t.Fatal(err)
	}
	return m, low, high
}

func hdapProfileForNameTest(t *testing.T, cfg Config, id string) APProfile {
	t.Helper()
	for _, p := range cfg.APProfiles {
		if p.AP == id {
			return p
		}
	}
	t.Fatal("profile missing", id)
	return APProfile{}
}

func TestHDAPRenameHTTPUpdatesPeerAndPreservesOtherConfiguration(t *testing.T) {
	m, low, high := offlineHDAPNameFixture(t)
	m.mu.Lock()
	m.rrmJobs["in-progress"] = RRMJob{State: "applying"}
	before, generation := m.config, m.configurationGeneration
	m.mu.Unlock()
	w := callManagement(t, m, "POST", "aps/"+low+"/label", map[string]string{"name": "Hall"})
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg := m.snapshot()
	if hdapProfileForNameTest(t, cfg, low).Name != "Hall_01" || hdapProfileForNameTest(t, cfg, high).Name != "Hall_02" {
		t.Fatal("label did not rename both stored HDAP identities", cfg.APProfiles)
	}
	for _, id := range []string{low, high} {
		current, _ := json.Marshal(hdapProfileForNameTest(t, cfg, id).Options)
		previous, _ := json.Marshal(hdapProfileForNameTest(t, before, id).Options)
		if string(current) != string(previous) {
			t.Fatal("name edit changed non-name options", id)
		}
	}
	m.mu.Lock()
	changedGeneration := m.configurationGeneration != generation
	m.mu.Unlock()
	if changedGeneration {
		t.Fatal("name-only edit changed the wireless dispatch generation")
	}
	upper := hdapProfileForNameTest(t, cfg, high)
	upper.Name = "Upstairs_02" // settings editor submits the displayed suffix
	echo := uint8(35)
	upper.Options.EchoSeconds = &echo
	w = callManagement(t, m, "POST", "aps/"+high+"/settings", upper)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg = m.snapshot()
	left, right := hdapProfileForNameTest(t, cfg, low), hdapProfileForNameTest(t, cfg, high)
	if left.Name != "Upstairs_01" || right.Name != "Upstairs_02" || left.Options.EchoSeconds != nil || right.Options.EchoSeconds == nil || *right.Options.EchoSeconds != 35 {
		t.Fatal("settings rename duplicated suffixes or copied peer parameters", left, right)
	}
	right.Name = "Nested_02_02" // the base itself ends with a direction-like suffix
	w = callManagement(t, m, "POST", "aps/"+high+"/settings", right)
	if w.Code != 202 || m.apDisplayName(low) != "Nested_02_01" || m.apDisplayName(high) != "Nested_02_02" {
		t.Fatal("settings stripped the displayed suffix twice", w.Code, w.Body.String())
	}
	restored, _ := meshRestoreManager(t, filepath.Dir(m.path))
	if restored.apDisplayName(low) != "Nested_02_01" || restored.apDisplayName(high) != "Nested_02_02" {
		t.Fatal("paired names were not durable")
	}
}

func TestHDAPRenameUnchangedBasePreservesNativeStalePeerBranch(t *testing.T) {
	m, low, high := offlineHDAPNameFixture(t)
	m.mu.Lock()
	setAPName(&m.config, low, "Old_01")
	setAPName(&m.config, high, "Different_02")
	m.mu.Unlock()
	w := callManagement(t, m, "POST", "aps/"+low+"/label", map[string]string{"name": "Old"})
	if w.Code != 200 || m.apDisplayName(low) != "Old_01" || m.apDisplayName(high) != "Different_02" {
		t.Fatal("same-base update took the native rename branch", w.Code, w.Body.String(), m.apDisplayName(high))
	}
}

func TestHDAPRenameValidatesSuffixAndDerivedLengthBeforeSavingEitherHalf(t *testing.T) {
	m, low, high := offlineHDAPNameFixture(t)
	valid := strings.Repeat("中", 50) + "_01"
	w := callManagement(t, m, "POST", "aps/"+low+"/label", map[string]string{"name": valid})
	if w.Code != 200 || m.apDisplayName(low) != valid || m.apDisplayName(high) != strings.Repeat("中", 50)+"_02" {
		t.Fatal("valid 50-character base plus HDAP suffix was rejected", w.Code, w.Body.String())
	}
	for _, name := range []string{"Wrong_02", strings.Repeat("😀", 50)} {
		w = callManagement(t, m, "POST", "aps/"+low+"/label", map[string]string{"name": name})
		if w.Code != 400 || m.apDisplayName(low) != valid || m.apDisplayName(high) != strings.Repeat("中", 50)+"_02" {
			t.Fatal("invalid rename partially changed one half", w.Code, w.Body.String())
		}
	}
}

func TestHDAPRenameFinishesDuringHeldACKWithoutInvalidatingSessionWork(t *testing.T) {
	m, e := testController(t)
	low, high := "02:00:00:00:00:a1", "02:00:00:00:00:a3"
	f, ap := newDeferredAP(t, e, hdapJoinOptions(low, high, "", true))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := e.Request(ctx, low, 7, nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	generation, master := m.configurationGeneration, m.masterPolicyGenerations[low]
	m.mu.Unlock()
	entered, release := holdInterleaveACK(t, f)
	done := make(chan error, 1)
	go func() { _, err := e.Request(cweng.PinAP(ctx, ap), low, 7, nil); done <- err }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("command did not reach the held ACK")
	}
	w := callManagement(t, m, "POST", "aps/"+high+"/label", map[string]string{"name": "Office"})
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	profile := hdapProfileForNameTest(t, m.snapshot(), low)
	w = callManagement(t, m, "POST", "aps/"+low+"/settings", profile)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	changed := m.configurationGeneration != generation || m.masterPolicyGenerations[low] != master
	m.mu.Unlock()
	if changed {
		t.Fatal("name edit invalidated in-flight session or RF work")
	}
	release(packet)
	if err := <-done; err != nil {
		t.Fatal("held command lost its ACK after paired rename", err)
	}
	if m.apDisplayName(low) != "Office_01" || m.apDisplayName(high) != "Office_02" {
		t.Fatal("rename during held ACK did not update both names")
	}
}
