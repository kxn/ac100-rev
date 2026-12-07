package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/internal/eventlog"
)

// Role/capabilities come through the real Join decoder so inventory polling
// cannot overwrite a test-only Manager snapshot with a different live AP.
func newMeshDeferredAP(t *testing.T, e *cweng.Engine, product ...uint8) (*deferredAP, cweng.APStatus) {
	t.Helper()
	f, ap := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		els := p.Elements[:0]
		for _, el := range p.Elements {
			if el.Type != 0x32 {
				els = append(els, el)
			}
		}
		p.Elements = els
		caps := binary.BigEndian.AppendUint32(nil, 1<<11)
		caps = binary.BigEndian.AppendUint32(caps, 1<<12)
		p.Elements = append(p.Elements, capwap.Element{Type: 0x32, Value: caps})
		metadata := make([]byte, 16)
		metadata[15] = 2
		metadata = append(metadata, 12, 1, 1, 13, 1, 0)
		if len(product) != 0 {
			metadata[len(metadata)-1] = product[0]
		}
		p.Elements = append(p.Elements, privateSetting(0x51, metadata), privateSetting(0x8f, []byte{0, 1, 0, 44, 0, 1, 2}))
	})
	if !ap.MeshDevice || !ap.HasCapability(44) || !ap.SupportsMeshBackhaulMode() {
		t.Fatal("Mesh fixture did not reach the live AP identity", ap)
	}
	return f, ap
}

func meshDispatchController(t *testing.T) (*Manager, *cweng.Engine, *deferredAP, cweng.APStatus) {
	t.Helper()
	m, e := testController(t)
	f, ap := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, ap)
	return m, e, f, ap
}

func initializeMeshDispatchAP(t *testing.T, m *Manager, e *cweng.Engine, f *deferredAP, ap cweng.APStatus) {
	t.Helper()
	barrier, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(barrier, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.packets = nil
	f.mu.Unlock()
	m.mu.Lock()
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	for i := range m.config.APProfiles {
		if m.config.APProfiles[i].AP == ap.ID {
			on := true
			m.config.APProfiles[i].Options.Mesh = &on
		}
	}
	m.mu.Unlock()
	m.meshConfigure(ap)
	m.masterTimeSyncNeeded(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	meshWireRecords(t, f, 4)
}

func TestMeshHTTPSubmitsEverySaveWhileManagerWorkerWaitsForACK(t *testing.T) {
	m, _, f, ap := meshDispatchController(t)
	entered, release := holdInterleaveACK(t, f)
	m.mu.Lock()
	m.masterReplayVersions = map[string]string{}
	delete(m.applied, ap.ID+"/mesh-network")
	m.meshMasterSnapshots = nil // force the background worker to initialize
	m.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("Manager worker never reached its held ACK")
	}
	// Public HTTP must submit now, even though this AP's reconciliation
	// worker cannot finish yet. Distinct values also verify no coalescing.
	for _, name := range []string{"FirstBackhaul", "SecondBackhaul", "SecondBackhaul"} {
		w := callManagement(t, m, "POST", "mesh", map[string]any{"ssid": name})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		var reply struct {
			Errors []map[string]string `json:"dispatch_errors"`
		}
		if json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Errors) != 0 {
			t.Fatal(w.Body.String())
		}
	}
	// The held native master batch is4 commands; the two changes each add
	// backhaul10+mode23, and the identical save still adds one mode23.
	m.mu.Lock()
	edit := m.meshMasterSnapshots[ap.ID].Controls.Edit
	m.mu.Unlock()
	if edit != 3 {
		t.Fatal("HTTP waited for the worker or merged accepted settings", edit)
	}
	release(held)
	rows := meshWireRecords(t, f, 13)
	if len(rows) != 13 {
		t.Fatal("unexpected callback replay after the blocked worker resumed", rows)
	}
	for i, typ := range []uint16{10, 23, 10, 23, 23} {
		if rows[8+i].Type != typ {
			t.Fatal("HTTP events did not preserve their field/FIFO order", rows[8:])
		}
	}
	if string(bytes.TrimRight(rows[8].Value[:32], "\x00")) != "FirstBackhaul" || string(bytes.TrimRight(rows[10].Value[:32], "\x00")) != "SecondBackhaul" {
		t.Fatal("a later save rewrote an already accepted packet")
	}
}

func TestMeshHTTPGlobalFieldsSubmitAcrossAllAPsInNativePhaseOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log, err := eventlog.Open(path, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	m, e := testController(t, func(e *cweng.Engine) { e.Events = log })
	fa, a := newMeshDeferredAP(t, e)
	fb, b := newMeshDeferredAP(t, e)
	m.mu.Lock()
	m.config.Mesh = meshFixture()
	m.known[a.ID], m.known[b.ID] = a, b
	m.mu.Unlock()
	for _, ap := range []cweng.APStatus{a, b} {
		fake := fa
		if ap.ID == b.ID {
			fake = fb
		}
		initializeMeshDispatchAP(t, m, e, fake, ap)
	}
	meshWireRecords(t, fa, 4)
	meshWireRecords(t, fb, 4)
	w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": false, "ssid": "Changed", "web_password": "Changed1234", "auto_add": false})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	meshWireRecords(t, fa, 9)
	meshWireRecords(t, fb, 9)
	log.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("Changed1234")) || bytes.Contains(data, []byte("mesh-test-key")) {
		t.Fatal("field-order diagnostics disclosed credentials")
	}
	fields := []uint16{}
	commands := []uint64{}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var row struct {
			Event    string `json:"event"`
			Field    uint16 `json:"field"`
			Command  uint64 `json:"command_id"`
			Accepted bool   `json:"accepted"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		if row.Event == "mesh.management_field_submitted" {
			if !row.Accepted || row.Command == 0 {
				t.Fatal("native field did not actually enter the Engine FIFO", row)
			}
			fields = append(fields, row.Field)
			commands = append(commands, row.Command)
		}
	}
	if !reflect.DeepEqual(fields, []uint16{21, 21, 10, 10, 15, 15, 14, 14, 23, 23}) {
		t.Fatal("global setter was dispatched per AP rather than per field", fields)
	}
	for i := 1; i < len(commands); i++ {
		if commands[i] <= commands[i-1] {
			t.Fatal("diagnostic phase order disagrees with real queue submission", commands)
		}
	}
}

func TestMeshMasterCallbackSubmitsWithoutWorkerAndResyncDoesNotDuplicate(t *testing.T) {
	m, _, f, ap := meshDispatchController(t)
	entered, release := holdInterleaveACK(t, f)
	m.masterTimeSyncNeeded(ap)
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-time.After(time.Second):
		t.Fatal("master callback deferred its Mesh sender to a background poll")
	}
	m.resyncConfiguration(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	release(held)
	rows := meshWireRecords(t, f, 8)
	if len(rows) != 8 {
		t.Fatal("resync tail repeated the already submitted native master callback", rows)
	}
	until := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		state := m.status[ap.ID+"/mesh-network"].State
		m.mu.Unlock()
		if state == "acknowledged" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("resync discarded the native callback's pending ACK", state)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMeshHTTPSavedRequestSurvivesCallerCancellation(t *testing.T) {
	m, _, f, _ := meshDispatchController(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "http://localhost/api/mesh", bytes.NewBufferString(`{"web_password":"Changed1234"}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	rows := meshWireRecords(t, f, 6)
	if rows[4].Type != 15 || rows[5].Type != 23 {
		t.Fatal("a committed business event was canceled with its HTTP waiter", rows)
	}
}

func TestMeshHTTPDisablePreservesDiscoveryAndRecoveryFlagSemantics(t *testing.T) {
	m, _, _, _ := meshDispatchController(t)
	start := time.Now()
	m.mu.Lock()
	_ = m.startMeshDiscoveryLocked(context.Background(), start, nil, false)
	m.meshDiscovery.Recovery = true
	m.meshDiscovery.WaitUntil = start.Add(time.Minute)
	deadline := m.meshDiscovery.Deadline
	m.mu.Unlock()
	for _, recover := range []bool{false, true} {
		m.mu.Lock()
		m.config.Mesh.Enabled = true
		m.meshDiscovery.Recovery = true
		m.meshDiscovery.WaitUntil = start.Add(time.Minute)
		m.mu.Unlock()
		w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": false, "recover_known": recover})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		m.mu.Lock()
		d := m.meshDiscovery
		m.mu.Unlock()
		if d.State != 1 || !d.Deadline.Equal(deadline) || d.Recovery == recover || d.WaitUntil.IsZero() != recover {
			t.Fatal("global disable confused recovery cancellation with discovery stop", recover, d)
		}
	}
}

func TestMeshGlobalOffCannotBeReopenedByGenericAPSettings(t *testing.T) {
	m, _, f, ap := meshDispatchController(t)
	if w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": false}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	meshWireRecords(t, f, 6)
	if err := m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows := meshWireRecords(t, f, 6)
	if len(rows) != 6 || rows[4].Type != 21 || rows[4].Value[1] != 0 || rows[5].Type != 23 {
		t.Fatal("AP settings bypassed the native global Mesh gate", rows)
	}
}

func TestMeshUnconfiguredMasterStillDisablesResidualAPMeshState(t *testing.T) {
	m, e := testController(t)
	f, ap := newMeshDeferredAP(t, e)
	rows := meshWireRecords(t, f, 4)
	for i, typ := range []uint16{11, 21, 14, 23} {
		if rows[i].Type != typ {
			t.Fatal("missing native disabled-default master control", rows)
		}
	}
	if rows[1].Value[1] != 0 || rows[2].Value[0] != 0 || rows[3].Value[0] != 1 || m.config.Mesh != nil {
		t.Fatal("unconfigured controller left AP Mesh state enabled or changed native mode1", rows)
	}
	m.mu.Lock()
	child := "02:00:00:00:00:11"
	m.known[child] = cweng.APStatus{ID: child, MeshDevice: true, MeshParent: ap.ID}
	m.mu.Unlock()
	m.masterTimeSyncNeeded(ap)
	rows = meshWireRecords(t, f, 8)
	if rows[4].Type != 11 || binary.BigEndian.Uint16(rows[4].Value) != 1 {
		t.Fatal("global off should not replace the known-identity list with an invented empty list", rows)
	}
}

func TestMeshGlobalSwitchPersistsNativeLocalBitsAcrossReenableAndMaster(t *testing.T) {
	m, _, f, ap := meshDispatchController(t)
	on := true
	m.mu.Lock()
	// Offline CAPs participate in the native database pass too. Child and
	// non-Mesh rows are outside mask0xe0000 and must retain their local bit.
	for _, row := range []cweng.APStatus{
		{ID: "offline-cap", MeshDevice: true},
		{ID: "offline-router", MeshDevice: true, ProductType: 1},
		{ID: "offline-xvr", MeshDevice: true, ProductType: 3},
		{ID: "offline-child", MeshDevice: true, MeshParent: ap.ID},
		{ID: "ordinary"},
	} {
		row.GeneralCapabilities = []uint32{0, 1 << 12}
		m.known[row.ID] = row
		m.config.APProfiles = append(m.config.APProfiles, APProfile{AP: row.ID, Name: "Preserved", Group: "", Options: APOptions{Mesh: &on}})
	}
	m.mu.Unlock()
	for _, enable := range []bool{false, true} {
		w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": enable})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		data, err := os.ReadFile(m.path)
		if err != nil {
			t.Fatal(err)
		}
		var stored Config
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatal(err)
		}
		for _, p := range stored.APProfiles {
			want := p.AP == "offline-child" || p.AP == "ordinary" || enable && (p.AP == "offline-router" || p.AP == "offline-xvr")
			if p.Options.Mesh == nil || *p.Options.Mesh != want {
				t.Fatalf("enable=%v AP=%s stored local Mesh=%v, want %v", enable, p.AP, p.Options.Mesh, want)
			}
			if p.AP != ap.ID && p.Name != "Preserved" {
				t.Fatal("global switch rewrote unrelated profile fields", p)
			}
		}
	}
	rows := meshWireRecords(t, f, 8)
	if rows[4].Type != 21 || rows[4].Value[1] != 0 || rows[6].Type != 21 || rows[6].Value[1] != 0 {
		t.Fatal("ordinary CAP recovered its stale true bit when global Mesh reopened", rows)
	}
	m.masterTimeSyncNeeded(ap)
	rows = meshWireRecords(t, f, 12)
	if rows[9].Type != 21 || rows[9].Value[1] != 0 {
		t.Fatal("later master callback restored the pre-disable local switch", rows)
	}
}

func TestMeshAPSettingsCannotChangeLocalSwitchWhileGlobalDisabled(t *testing.T) {
	m, _, f, ap := meshDispatchController(t)
	if w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": false}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	on := true
	w := callManagement(t, m, "POST", "aps/"+ap.ID+"/settings", APProfile{Name: "Changed name", Options: APOptions{Mesh: &on}})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg := m.snapshot()
	o, err := effectiveAPOptions(cfg, ap)
	if err != nil || o.Mesh == nil || *o.Mesh {
		t.Fatal("AP editor changed the stored byte behind a closed global gate", o.Mesh, err)
	}
	if w := callManagement(t, m, "POST", "mesh", map[string]any{"enabled": true}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	rows := meshWireRecords(t, f, 8)
	if rows[6].Type != 21 || rows[6].Value[1] != 0 {
		t.Fatal("ignored local edit took effect when global Mesh reopened", rows)
	}
}

func TestMeshAPSettingsPreserveOmittedLocalSwitchAndForceRouterOn(t *testing.T) {
	m, _, _, ap := meshDispatchController(t)
	off := false
	router := cweng.APStatus{ID: "02:00:00:00:00:77", MeshDevice: true, ProductType: 1, GeneralCapabilities: []uint32{0, 1 << 12}}
	m.mu.Lock()
	m.known[router.ID] = router
	m.config.APProfiles = append(m.config.APProfiles, APProfile{AP: router.ID, Options: APOptions{Mesh: &off}})
	m.mu.Unlock()
	for _, p := range []APProfile{{AP: ap.ID, Name: "Renamed"}, {AP: router.ID, Options: APOptions{Mesh: &off}}} {
		w := callManagement(t, m, "POST", "aps/"+p.AP+"/settings", p)
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	cfg := m.snapshot()
	for _, p := range cfg.APProfiles {
		if (p.AP == ap.ID || p.AP == router.ID) && (p.Options.Mesh == nil || !*p.Options.Mesh) {
			t.Fatal("AP editor lost a stored bit or failed the router override", p)
		}
	}
}
