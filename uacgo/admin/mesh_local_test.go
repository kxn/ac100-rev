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

func TestMeshMasterStoresForcedLocalBitAtNativeSubmissionBoundary(t *testing.T) {
	for _, failList := range []bool{true, false} {
		t.Run(map[bool]string{true: "list_submission_failed", false: "enable_submission_failed"}[failList], func(t *testing.T) {
			m, e := testController(t)
			f, ap := newMeshDeferredAP(t, e, 1)
			initializeMeshDispatchAP(t, m, e, f, ap)
			if roamingRole(ap) != 3 {
				t.Fatal("fixture is not a native CAP router", ap.ProductType)
			}
			entered, release := holdInterleaveACK(t, f)
			if _, err := e.QueueAP(context.Background(), ap, 7, nil); err != nil {
				t.Fatal(err)
			}
			var held *capwap.ParsedPacket
			select {
			case held = <-entered:
			case <-time.After(time.Second):
				t.Fatal("blocking command did not reach AP")
			}
			e.SetResourceLimits(e.MaxAPSessions(), 1)
			if failList {
				if _, err := e.QueueAP(context.Background(), ap, 7, nil); err != nil {
					t.Fatal(err)
				}
			}
			m.mu.Lock()
			for i := range m.config.APProfiles {
				if m.config.APProfiles[i].AP == ap.ID {
					off := false
					m.config.APProfiles[i].Options.Mesh = &off
				}
			}
			other := "offline-other"
			m.masterPolicyGenerations[other] = 19
			generation := m.masterPolicyGenerations[ap.ID]
			m.mu.Unlock()
			m.masterTimeSyncNeeded(ap)
			cfg := m.snapshot()
			if got := meshLocalSwitch(cfg, ap); got == failList {
				t.Fatalf("failList=%v: local bit=%v, changed on the wrong side of member-list submission", failList, got)
			}
			if !failList {
				var stored Config
				data, err := os.ReadFile(m.path)
				if err != nil || json.Unmarshal(data, &stored) != nil || !meshLocalSwitch(stored, ap) {
					t.Fatal("successful list submission did not persist the forced bit", err)
				}
			}
			m.mu.Lock()
			if m.masterPolicyGenerations[ap.ID] != generation+1 || m.masterPolicyGenerations[other] != 19 {
				t.Error("native local DB update created extra master events")
			}
			m.mu.Unlock()
			release(held)
		})
	}
}

func TestMeshLocalHTTPSubmitsEveryToggleWithoutWaitingForMasterACK(t *testing.T) {
	m, _, f, ap := meshDispatchController(t)
	entered, release := holdInterleaveACK(t, f)
	m.masterTimeSyncNeeded(ap)
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-time.After(time.Second):
		t.Fatal("master member list did not reach AP")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for _, enabled := range []bool{false, true, false} {
		w := callManagement(t, m, "POST", "aps/"+ap.ID+"/settings", APProfile{Options: APOptions{Mesh: &enabled}})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		var result struct {
			Errors []map[string]string `json:"dispatch_errors"`
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Errors) != 0 {
			t.Fatal("local edit did not synchronously submit", w.Body.String())
		}
	}
	m.mu.Lock()
	serial := m.meshLocalEdits[ap.ID]
	m.mu.Unlock()
	if serial != 3 {
		t.Fatal("local HTTP writes were merged behind master ACK", serial)
	}
	release(held)
	rows := meshWireRecords(t, f, 11)
	for i, enabled := range []byte{0, 1, 0} {
		if rows[8+i].Type != 21 || rows[8+i].Value[1] != enabled {
			t.Fatal("local toggles replayed master/mode or lost an intermediate value", rows)
		}
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	if rows := meshWireRecords(t, f, 11); len(rows) != 11 {
		t.Fatal("worker duplicated a synchronous local edit", rows)
	}
	// Unchanged edits are native no-ops, unlike global do_settings mode23.
	off := false
	if w := callManagement(t, m, "POST", "aps/"+ap.ID+"/settings", APProfile{Options: APOptions{Mesh: &off}}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if rows := meshWireRecords(t, f, 11); len(rows) != 11 {
		t.Fatal("unchanged local byte produced a new Mesh command", rows)
	}
}

func TestMeshMasterForcedLocalBitSurvivesRoleChangeWithoutReplay(t *testing.T) {
	m, e := testController(t)
	f, ap := newMeshDeferredAP(t, e, 3)
	initializeMeshDispatchAP(t, m, e, f, ap)
	m.mu.Lock()
	for i := range m.config.APProfiles {
		if m.config.APProfiles[i].AP == ap.ID {
			off := false
			m.config.APProfiles[i].Options.Mesh = &off
		}
	}
	m.mu.Unlock()
	m.masterTimeSyncNeeded(ap)
	meshWireRecords(t, f, 8)
	m.applyMesh(context.Background(), ap, m.snapshot())
	if rows := meshWireRecords(t, f, 8); len(rows) != 8 {
		t.Fatal("stored forced bit caused another initialization", rows)
	}
	// Once the role becomes ordinary CAP, its stored byte is authoritative.
	ap.ProductType = 0
	if !meshPolicyEnabled(m.snapshot().Mesh, ap, m.snapshot()) {
		t.Fatal("role transition lost the DB byte set by the earlier master")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMeshLocalOldNegativeACKCannotOverwriteRepeatedValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log, err := eventlog.Open(path, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	m, e := testController(t, func(e *cweng.Engine) { e.Events = log })
	f, ap := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, ap)
	entered := make(chan *capwap.ParsedPacket, 3)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) {
		f.mu.Lock()
		f.dropACK = true
		f.mu.Unlock()
		entered <- p
	}
	f.mu.Unlock()
	next := func() *capwap.ParsedPacket {
		t.Helper()
		select {
		case p := <-entered:
			return p
		case <-time.After(time.Second):
			t.Fatal("local switch command did not reach AP")
			return nil
		}
	}
	ack := func(p *capwap.ParsedPacket, code byte) {
		t.Helper()
		rsp, _ := capwap.NewParsedPacket(8)
		rsp.Control.SeqNum = p.Control.SeqNum
		rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, code}}}
		if _, err := f.conn.Write(rsp.Assemble()); err != nil {
			t.Fatal(err)
		}
	}
	for _, enabled := range []bool{false, true, false} {
		w := callManagement(t, m, "POST", "aps/"+ap.ID+"/settings", APProfile{Options: APOptions{Mesh: &enabled}})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	ack(next(), 1)
	ack(next(), 0)
	last := next() // last value equals the first; keep its ACK outstanding
	deadline := time.Now().Add(time.Second)
	for {
		data, _ := os.ReadFile(path)
		observed := false
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
			var row struct {
				Event string `json:"event"`
				Local uint64 `json:"local_sequence"`
			}
			if json.Unmarshal(line, &row) == nil && row.Event == "mesh.runtime_result_ignored" && row.Local == 1 {
				observed = true
			}
		}
		if observed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old negative ACK was not fenced by its local edit identity")
		}
		time.Sleep(time.Millisecond)
	}
	m.mu.Lock()
	state := m.status[ap.ID+"/mesh-network"].State
	m.mu.Unlock()
	if state != "queued" {
		t.Fatal("an old completion overwrote the current identical value", state)
	}
	f.mu.Lock()
	f.onCommand, f.dropACK = nil, false
	f.mu.Unlock()
	ack(last, 0)
	deadline = time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		state = m.status[ap.ID+"/mesh-network"].State
		m.mu.Unlock()
		if state == "acknowledged" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("last local edit ACK did not finish", state)
		}
		time.Sleep(time.Millisecond)
	}
}
