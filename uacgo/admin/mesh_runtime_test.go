package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/internal/eventlog"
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
	// Exercise the real configuration boundary while async Mesh ACKs may
	// still finish. Calling the locked helper directly bypasses its mutex.
	if w := callManagement(t, m, "POST", "ap-defaults", map[string]any{"led": true}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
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

func TestMeshRuntimeOldNegativeACKCannotOverwriteSameGenerationEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log, err := eventlog.Open(path, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	m, e := testController(t, func(e *cweng.Engine) { e.Events = log })
	f, ap := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, ap)
	entered := make(chan *capwap.ParsedPacket, 2)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) {
		f.mu.Lock()
		f.dropACK = true
		f.mu.Unlock()
		entered <- p
	}
	f.mu.Unlock()
	post := func() {
		t.Helper()
		if w := callManagement(t, m, "POST", "mesh", map[string]any{}); w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	next := func() *capwap.ParsedPacket {
		t.Helper()
		select {
		case p := <-entered:
			return p
		case <-time.After(time.Second):
			t.Fatal("mode edit did not reach AP")
			return nil
		}
	}
	ack := func(p *capwap.ParsedPacket, result byte) {
		t.Helper()
		rsp, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
		rsp.Control.SeqNum = p.Control.SeqNum
		rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, result}}}
		if _, err := f.conn.Write(rsp.Assemble()); err != nil {
			t.Fatal(err)
		}
	}
	post()
	first := next()
	m.mu.Lock()
	generation := m.masterPolicyGenerations[ap.ID]
	m.mu.Unlock()
	post()
	ack(first, 1)
	second := next() // first transport completed; this ACK is still held
	deadline := time.Now().Add(time.Second)
	for {
		data, _ := os.ReadFile(path)
		finished := false
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
			var row struct {
				Event    string `json:"event"`
				Sequence uint64 `json:"sequence"`
			}
			if json.Unmarshal(line, &row) == nil && row.Sequence == 1 && (row.Event == "mesh.runtime_result" || row.Event == "mesh.runtime_result_ignored") {
				finished = true
			}
		}
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first business ACK result was not observed")
		}
		time.Sleep(time.Millisecond)
	}
	m.mu.Lock()
	current, currentGeneration := m.status[ap.ID+"/mesh-network"], m.masterPolicyGenerations[ap.ID]
	m.mu.Unlock()
	if current.State != "queued" || currentGeneration != generation {
		t.Fatal("old negative ACK overwrote the next identical edit", current)
	}
	f.mu.Lock()
	f.onCommand = nil
	f.dropACK = false
	f.mu.Unlock()
	ack(second, 0)
	deadline = time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		state := m.status[ap.ID+"/mesh-network"].State
		m.mu.Unlock()
		if state == "acknowledged" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second business result never completed", state)
		}
		time.Sleep(time.Millisecond)
	}
	if rows := meshWireRecords(t, f, 6); len(rows) != 6 || rows[4].Type != 23 || rows[5].Type != 23 {
		t.Fatal("accepted edits lost their FIFO order", rows)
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
	// Exercise the real configuration boundary while async Mesh ACKs may
	// still finish. Calling the locked helper directly bypasses its mutex.
	if w := callManagement(t, m, "POST", "ap-defaults", map[string]any{"led": true}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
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
