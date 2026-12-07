package admin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func meshDeleteChild(t *testing.T, e *cweng.Engine, parent, identity string) (*deferredAP, cweng.APStatus) {
	t.Helper()
	f, ap := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		els := p.Elements[:0]
		for _, el := range p.Elements {
			if el.Type != 0x32 {
				els = append(els, el)
			}
		}
		p.Elements = els
		p.Elements = append(p.Elements, capwap.Element{Type: 0x32, Value: []byte{0, 0, 8, 0, 0, 0, 16, 0}})
		meta := make([]byte, 16)
		meta[15] = 2
		meta = append(meta, 12, 1, 1, 13, 1, 0)
		mac, _ := net.ParseMAC(parent)
		p.Elements = append(p.Elements, privateSetting(0x51, meta), privateSetting(0x8f, []byte{0, 1, 0, 44, 0, 1, 2}), meshSetting(capwap.VendorRecord{Type: 16, Value: append([]byte{1}, mac...)}))
		if identity != "" {
			mac, _ := net.ParseMAC(identity)
			p.Elements = append(p.Elements, capwap.Element{Type: 0x26, Value: append([]byte{0, 0, 0, 0, 0, 4, 0, 6}, mac...)})
		}
	})
	if roamingRole(ap) != 4 {
		t.Fatal("fixture did not enter RE-AP role", ap)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	return f, ap
}

func waitMeshDeleteReset(t *testing.T, f *deferredAP) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		f.mu.Lock()
		found := false
		for _, p := range f.packets {
			found = found || p.Control.MsgType == 17
		}
		f.mu.Unlock()
		if found {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("native AP-manager Reset was not sent")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMeshLocalCloseDeletesInventoryAndResourcesBeforeResetAndAllowsFreshJoin(t *testing.T) {
	m, e := testController(t, func(e *cweng.Engine) { e.MeshChildJoin = func([6]byte, [6]byte) bool { return true } })
	f, parent := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, parent)
	childWire, child := meshDeleteChild(t, e, parent.ID, "")
	m.mu.Lock()
	m.config.Services = []Service{{ID: "child-only", SSID: "Child", Security: "open", Enabled: true, Radios: []uint8{1}, APs: []string{child.ID}, Bindings: []ServiceBinding{{AP: child.ID, Radio: 1}}}, {ID: "global", SSID: "Global", Security: "open", Enabled: true, Radios: []uint8{1}}}
	m.assignments[child.ID] = map[string]map[uint8]uint8{"child-only": {1: 1}}
	m.owned[child.ID] = map[uint8]map[uint8]bool{1: {1: true}}
	m.mu.Unlock()
	off := false
	w := callManagement(t, m, "POST", "aps/"+parent.ID+"/settings", APProfile{Options: APOptions{Mesh: &off}})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	childKnown, identityCount := m.known[child.ID].ID != "", len(m.identities)
	_, childIdentity := m.identities[child.ID]
	m.mu.Unlock()
	if childKnown || identityCount == 0 {
		t.Fatal("delete did not remove child or also removed parent identity")
	}
	if childIdentity {
		t.Fatal("deleted child retained its entry-ID reservation")
	}
	rows := meshWireRecords(t, f, 7)
	if rows[4].Type != 21 || rows[4].Value[1] != 0 || rows[5].Type != 9 || rows[6].Type != 9 {
		t.Fatal("wrong native local-close sequence", rows)
	}
	parentMAC, _ := net.ParseMAC(parent.ID)
	childMAC, _ := net.ParseMAC(child.ID)
	if string(rows[5].Value[2:]) != string(parentMAC) || string(rows[6].Value[2:]) != string(childMAC) {
		t.Fatal("CAP preliminary and child Delete callback used wrong identities", rows)
	}
	waitMeshDeleteReset(t, childWire)
	for _, ap := range m.APs() {
		if ap.ID == child.ID {
			t.Fatal("deleted child reappeared through inventory polling")
		}
	}
	m.observeAPState(child)
	m.mu.Lock()
	m.mergeAPSnapshotLocked([]cweng.APStatus{child}, m.apStateSnapshotLocked())
	_, resurrected := m.known[child.ID]
	_, slots := m.assignments[child.ID]
	_, owned := m.owned[child.ID]
	cfg := m.config
	m.mu.Unlock()
	if resurrected || slots || owned {
		t.Fatal("old epoch or WLAN state survived deletion")
	}
	bound, _ := binding(cfg.Services[0], parent.ID, 1)
	if !cfg.Services[0].Enabled || bound || !cfg.Services[1].Enabled {
		t.Fatal("deletion changed the global service enable or broadened its empty explicit binding", cfg.Services)
	}
	for _, p := range cfg.APProfiles {
		if p.AP == child.ID {
			t.Fatal("deleted AP profile retained")
		}
	}
	_, fresh := meshDeleteChild(t, e, parent.ID, child.ID)
	if !fresh.ConnectedAt.After(child.ConnectedAt) {
		t.Fatal("new Join did not get a new connection")
	}
	m.mu.Lock()
	_, freshIdentity := m.identities[child.ID]
	removedFresh := m.removedAPStateLocked(fresh)
	m.mu.Unlock()
	if !freshIdentity {
		t.Fatal("deletion became a permanent MAC ban")
	}
	if removedFresh {
		t.Fatal("new connection was fenced by the old removal cutoff")
	}
}

func TestMeshGlobalBackhaulEditDeletesChildrenAndRecoverFlagPreservesThem(t *testing.T) {
	for _, recover := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary_edit", true: "recover_requested"}[recover], func(t *testing.T) {
			m, e := testController(t, func(e *cweng.Engine) { e.MeshChildJoin = func([6]byte, [6]byte) bool { return true } })
			f, parent := newMeshDeferredAP(t, e)
			initializeMeshDispatchAP(t, m, e, f, parent)
			wire, child := meshDeleteChild(t, e, parent.ID, "")
			w := callManagement(t, m, "POST", "mesh", map[string]any{"ssid": "ChangedBackhaul", "recover_known": recover})
			if w.Code != 202 {
				t.Fatal(w.Code, w.Body.String())
			}
			m.mu.Lock()
			_, present := m.known[child.ID]
			m.mu.Unlock()
			if present != recover {
				t.Fatal("child deletion ignored original recovery flag", recover, present)
			}
			if !recover {
				waitMeshDeleteReset(t, wire)
				rows := meshWireRecords(t, f, 7)
				if rows[4].Type != 10 || rows[5].Type != 23 || rows[6].Type != 9 || binary.BigEndian.Uint16(rows[6].Value) != 1 {
					t.Fatal("child deletion ran before changed-field submissions", rows)
				}
			}
		})
	}
}

func TestMeshRemovalJournalRecoversPartialStoresWithoutErasingNewJoin(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "interrupted_deletion", true: "newer_join"}[fresh], func(t *testing.T) {
			dir := t.TempDir()
			parent, child := "02:00:00:00:00:11", "02:00:00:00:00:17"
			cutoff := time.Now().Add(-time.Minute)
			connection := cutoff
			if fresh {
				connection = connection.Add(time.Second)
			}
			off := false
			cfg := Config{Mesh: meshFixture(), APProfiles: []APProfile{{AP: parent, Options: APOptions{Mesh: &off}}, {AP: child, Name: "Child profile", Options: APOptions{Mesh: &off}}}}
			known := map[string]cweng.APStatus{parent: {ID: parent, MeshDevice: true, GeneralCapabilities: []uint32{0, 1 << 12}}, child: {ID: child, MeshDevice: true, MeshParent: parent, ConnectedAt: connection, GeneralCapabilities: []uint32{0, 1 << 12}}}
			for name, value := range map[string]any{"controller.json": cfg, "known-aps.json": known, "ap-identities.json": map[string]apIdentity{parent: {ID: 1}, child: {ID: 2, Connection: connection}}, "ap-removals.json": map[string]time.Time{child: cutoff}, "wlan-state.json": wlanState{Assignments: WLANAssignments{child: {}}, Owned: map[string]map[uint8]map[uint8]bool{child: {}}}} {
				if err := atomicJSON(filepath.Join(dir, name), value); err != nil {
					t.Fatal(err)
				}
			}
			m, _ := meshRestoreManager(t, dir)
			_, present := m.known[child]
			if present != fresh {
				t.Fatal("removal recovery crossed connection generations", fresh, present)
			}
			found := false
			for _, p := range m.config.APProfiles {
				found = found || p.AP == child
			}
			if found != fresh {
				t.Fatal("interrupted deletion or old journal overwrote profile of another generation", fresh, found)
			}
			if !fresh && meshLocalSwitch(m.config, m.known[parent]) {
				t.Fatal("stale child inventory reopened the CAP on restart")
			}
		})
	}
}

func TestMeshGlobalDisableRemovesOfflineRouterBeforeCAPControlsEvenWithRecovery(t *testing.T) {
	m, e, f, parent := meshDispatchController(t)
	id := "02:00:00:00:00:17"
	epoch := time.Now().Add(-time.Hour)
	m.mu.Lock()
	m.known[id] = cweng.APStatus{ID: id, MeshDevice: true, ProductType: 1, Encapsulated: true, MeshParent: parent.ID, ConnectedAt: epoch, EntryID: 17}
	m.identities[id] = apIdentity{ID: 17, Connection: epoch}
	m.mu.Unlock()
	f.mu.Lock()
	f.dropACK = true // first native submission is the offline router Reset
	f.onCommand = func(p *capwap.ParsedPacket) {
		if p.Control.MsgType != 17 {
			return
		}
		for _, el := range p.Elements {
			if el.Type != 0x25 || len(el.Value) < 10 || binary.BigEndian.Uint16(el.Value[6:]) != 0x75 {
				continue
			}
			macs, _, err := capwap.ParseMeshPublic(el.Value[10:])
			if err != nil {
				continue
			}
			raw, err := capwap.AssembleMeshPublic(macs, []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}})
			if err != nil {
				continue
			}
			rsp, _ := capwap.NewParsedPacket(18)
			rsp.Control.SeqNum = p.Control.SeqNum
			rsp.Elements = []capwap.Element{privateSetting(0x75, raw)}
			_, _ = f.conn.Write(rsp.Assemble())
		}
	}
	f.mu.Unlock()
	w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": false, "recover_known": true})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result struct {
		Errors []map[string]string `json:"dispatch_errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Errors) != 0 {
		t.Fatal("offline router Reset did not submit", w.Body.String(), err)
	}
	waitMeshDeleteReset(t, f)
	rows := meshWireRecords(t, f, 6)
	if rows[4].Type != 21 || rows[5].Type != 23 {
		t.Fatal("CAP controls failed to follow the child Reset", rows)
	}
	m.mu.Lock()
	_, present := m.known[id]
	m.mu.Unlock()
	if present {
		t.Fatal("recovery flag incorrectly preserved role5 during global disable")
	}
	for _, ap := range e.APs() {
		if ap.ID == parent.ID && !ap.ConfigurationActive() {
			t.Fatal("forwarded router reset took the physical CAP offline")
		}
	}
}

func TestMeshDeletionStopsPendingPairJobAndLateACKCannotRestoreMembership(t *testing.T) {
	m, e := testController(t, func(e *cweng.Engine) { e.MeshChildJoin = func([6]byte, [6]byte) bool { return true } })
	f, parent := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, parent)
	_, child := meshDeleteChild(t, e, parent.ID, "")
	entered, release := holdInterleaveACK(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	jobs := make(chan MeshJob, 1)
	go func() { job, _ := m.meshAction(ctx, parent, "pair", []string{child.ID}); jobs <- job }()
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-ctx.Done():
		t.Fatal("pending pair request missing")
	}
	off := false
	if w := callManagement(t, m, "POST", "aps/"+parent.ID+"/settings", APProfile{Options: APOptions{Mesh: &off}}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	release(held)
	var job MeshJob
	select {
	case job = <-jobs:
	case <-ctx.Done():
		t.Fatal("old pair ACK did not complete")
	}
	if job.State != "stopped" {
		t.Fatal("late ACK revived a deleted child operation", job)
	}
	parent.Mesh = &cweng.MeshReport{FullTopologyAt: time.Now(), TopologyAt: time.Now(), Nodes: []cweng.MeshNode{{MAC: child.ID}}}
	m.observeMeshJobs([]cweng.APStatus{parent}, time.Now())
	cfg := m.snapshot()
	for _, row := range cfg.Mesh.Members {
		if row.MAC == child.ID && row.Allowed {
			t.Fatal("delayed topology report recreated positive membership", row)
		}
	}
}

func TestExplicitUnboundServiceHTTPPersistsEnabledWithoutCreatingAnyWLAN(t *testing.T) {
	m, _, wire, ap := meshDispatchController(t)
	s := Service{SSID: "Unbound", Security: "open", Enabled: true, Radios: []uint8{1}, BindingsExplicit: true}
	w := callManagement(t, m, "POST", "services", s)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg := m.snapshot()
	s = cfg.Services[0]
	if err := m.apply(context.Background(), ap, cfg.Services[0], cfg); err != nil {
		t.Fatal(err)
	}
	wire.mu.Lock()
	active := len(wire.active)
	wire.mu.Unlock()
	if active != 0 || m.assigned(ap.ID, s.ID, 1) != 0 {
		t.Fatal("explicit zero binding created a WLAN")
	}
	data, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	bound, _ := binding(stored.Services[0], ap.ID, 1)
	if !stored.Services[0].Enabled || bound || !stored.Services[0].BindingsExplicit {
		t.Fatal("storage converted an enabled unbound service into disabled or global", stored.Services[0])
	}
}

func TestMeshAPDeletionPersistenceFailureStillResetsWithoutDeleteCallbacks(t *testing.T) {
	m, e := testController(t, func(e *cweng.Engine) { e.MeshChildJoin = func([6]byte, [6]byte) bool { return true } })
	f, parent := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, parent)
	wire, child := meshDeleteChild(t, e, parent.ID, "")
	// Refuse the deletion journal's atomic replacement while allowing the
	// enclosing controller configuration save to succeed normally.
	if err := os.Mkdir(m.apRemovalsPath(), 0700); err != nil {
		t.Fatal(err)
	}
	w := callManagement(t, m, "POST", "mesh", map[string]any{"ssid": "ChangedBackhaul"})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result struct {
		Errors []map[string]string `json:"dispatch_errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Errors) != 1 || result.Errors[0]["ap_id"] != child.ID {
		t.Fatal("deletion persistence failure was not reported", err, w.Body.String())
	}
	waitMeshDeleteReset(t, wire)
	m.mu.Lock()
	_, known := m.known[child.ID]
	_, identity := m.identities[child.ID]
	_, removed := m.apRemovals[child.ID]
	m.mu.Unlock()
	if !known || !identity || removed {
		t.Fatal("failed DB deletion ran inventory-delete callbacks")
	}
	rows := meshWireRecords(t, f, 6)
	if rows[4].Type != 10 || rows[5].Type != 23 {
		t.Fatal("failed deletion changed field submission order", rows)
	}
	for _, row := range rows {
		if row.Type == 9 {
			t.Fatal("failed AP DB deletion ran the Mesh Delete unpair callback")
		}
	}
}
