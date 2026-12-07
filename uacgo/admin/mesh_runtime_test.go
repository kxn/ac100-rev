package admin

import (
	"context"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestMeshRuntimePartialEditAndIdenticalSaveDoNotReplayMaster(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice = true
	ap.GeneralCapabilities = []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2 | 4}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	meshWireRecords(t, f, 5)
	for i := 0; i < 2; i++ {
		beforeVersion, beforeRevision := m.applied[ap.ID+"/mesh-network"], m.batchRevision[ap.ID]
		w := callManagement(t, m, "POST", "mesh", map[string]any{"web_password": "Changed1234"})
		if w.Code != 202 || m.config.Mesh.BackhaulMode != 2 || !m.config.Mesh.Enabled || m.config.Mesh.SSID != "Backhaul" || !m.config.Mesh.AutoAdd {
			t.Fatal("partial setter did not inherit native settings", w.Code, w.Body.String())
		}
		m.applyMesh(context.Background(), ap, m.snapshot())
		want := 7 + i
		rows := meshWireRecords(t, f, want)
		if len(rows) != want || rows[want-1].Type != 23 || i == 0 && rows[5].Type != 15 {
			t.Fatal("setter must send changed password and always send explicit/inherited mode", rows)
		}
		if i == 1 && (m.applied[ap.ID+"/mesh-network"] != beforeVersion || m.batchRevision[ap.ID] != beforeRevision) {
			t.Fatal("unchanged setter's mode notification polluted configuration identity")
		}
	}
	cfg := m.snapshot()
	on := true
	cfg.APDefaults.LED = &on
	if err := m.saveManagement(cfg); err != nil {
		t.Fatal(err)
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	if rows := meshWireRecords(t, f, 8); len(rows) != 8 {
		t.Fatal("unrelated setting caused Mesh or WAN replay", rows)
	}
	m.masterTimeSyncNeeded(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows := meshWireRecords(t, f, 13)
	for i, typ := range []uint16{11, 21, 14, 23, 24} {
		if rows[8+i].Type != typ {
			t.Fatal("actual master must still initialize the complete Mesh callback", rows)
		}
	}
}

func TestMeshRuntimeFieldEditsRespectSetterOrder(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice, ap.GeneralCapabilities = true, []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	meshWireRecords(t, f, 4)
	w := callManagement(t, m, "POST", "mesh", map[string]any{
		"enabled": false, "ssid": "Changed", "web_password": "Changed1234", "auto_add": false,
	})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows := meshWireRecords(t, f, 9)
	for i, typ := range []uint16{21, 10, 15, 14, 23} {
		if rows[4+i].Type != typ {
			t.Fatal("global setter switch/credentials/auto/mode order", rows)
		}
	}
	if len(rows) != 9 {
		t.Fatal("runtime edit also sent a master-only member list", rows)
	}
}

func TestMeshRuntimeNegativeACKDoesNotTruncateOrScheduleBusinessReplay(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice, ap.GeneralCapabilities = true, []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2 | 4}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	m.applyMesh(canceled, ap, m.snapshot())
	if m.applied[ap.ID+"/mesh-network"] != "" {
		t.Fatal("canceled producer consumed a master callback without submitting it")
	}
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0x76, 1
	f.mu.Unlock()
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows := meshWireRecords(t, f, 5)
	if len(rows) != 5 || rows[4].Type != 24 {
		t.Fatal("an asynchronous negative ACK suppressed later native sender calls", rows)
	}
	m.mu.Lock()
	st := m.status[ap.ID+"/mesh-network"]
	if st.State != "failed" {
		m.mu.Unlock()
		t.Fatal("negative ACK was reported as application success", st)
	}
	st.At = time.Now().Add(-time.Minute)
	m.status[ap.ID+"/mesh-network"] = st
	m.mu.Unlock()
	m.applyMesh(context.Background(), ap, m.snapshot())
	if len(meshWireRecords(t, f, 5)) != 5 {
		t.Fatal("ACK failure manufactured a30-second business callback")
	}
	m.masterTimeSyncNeeded(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	if rows := meshWireRecords(t, f, 10); len(rows) != 10 {
		t.Fatal("real master could not retry the failed initialization", rows)
	}
}

func TestMeshRuntimeCanceledOldWaitCannotOverwriteSameGenerationEdit(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice, ap.GeneralCapabilities = true, []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	meshWireRecords(t, f, 4)
	entered, release := holdInterleaveACK(t, f)
	if w := callManagement(t, m, "POST", "mesh", map[string]any{}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldDone := make(chan struct{})
	go func() { defer close(oldDone); m.applyMesh(ctx, ap, m.snapshot()) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("first mode edit was not submitted")
	}
	m.mu.Lock()
	generation, edit := m.masterPolicyGenerations[ap.ID], m.meshMasterSnapshots[ap.ID].Controls.Edit
	m.mu.Unlock()
	if w := callManagement(t, m, "POST", "mesh", map[string]any{}); w.Code != 202 {
		t.Fatal(w.Code)
	}
	newDone := make(chan struct{})
	go func() { defer close(newDone); m.applyMesh(context.Background(), ap, m.snapshot()) }()
	deadline := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		submitted := m.meshMasterSnapshots[ap.ID].Controls.Edit != edit
		m.mu.Unlock()
		if submitted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("next edit was blocked waiting for the first ACK")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-oldDone:
	case <-time.After(time.Second):
		t.Fatal("canceled caller did not stop waiting")
	}
	m.mu.Lock()
	current := m.status[ap.ID+"/mesh-network"]
	currentGeneration := m.masterPolicyGenerations[ap.ID]
	m.mu.Unlock()
	if current.State != "queued" || currentGeneration != generation {
		t.Fatal("old wait overwrote the new edit, or identical save manufactured a master event", current)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	select {
	case <-newDone:
	case <-time.After(time.Second):
		t.Fatal("new edit did not finish after the held transport ACK")
	}
	if rows := meshWireRecords(t, f, 6); len(rows) != 6 || rows[4].Type != 23 || rows[5].Type != 23 {
		t.Fatal("accepted same-generation edits did not keep their FIFO order", rows)
	}
}

func TestMeshRuntimeUnrelatedEditKeepsPendingWANACKValid(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice, ap.GeneralCapabilities = true, []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2 | 4}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	meshWireRecords(t, f, 5)
	entered, release := holdInterleaveACK(t, f)
	m.refreshMeshWAN(context.Background())
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("WAN refresh did not reach AP")
	}
	cfg := m.snapshot()
	on := true
	cfg.APDefaults.LED = &on
	if err := m.saveManagement(cfg); err != nil {
		t.Fatal(err)
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	release(packet)
	deadline := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		state := m.status[ap.ID+"/mesh-wan-status"].State
		m.mu.Unlock()
		if state == "acknowledged" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unrelated configuration edit invalidated a runtime WAN ACK", state)
		}
		time.Sleep(time.Millisecond)
	}
	if len(meshWireRecords(t, f, 6)) != 6 {
		t.Fatal("unrelated edit caused another WAN send")
	}
}

func TestMeshManagementPasswordUsesOriginalLuaValidationWhileDisabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, tc := range []struct {
			password string
			valid    bool
		}{
			{"Abc123", true}, {"Ab_~!@#$%^&*()1", true}, {"Abc123456789012", true},
			{"Ab cd12", false}, {"Ab\tcd12", false}, {"Abc12", false},
			{"Abc1234567890123X", false}, {"密码Abc123", false},
		} {
			p := meshFixture()
			p.Enabled, p.WebPassword = enabled, tc.password
			if got := validateMesh(p) == nil; got != tc.valid {
				t.Fatal("original check_web_password differs", enabled, tc.password, got, tc.valid)
			}
		}
	}
}
