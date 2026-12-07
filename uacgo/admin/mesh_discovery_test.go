package admin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"uacgo/cweng"
)

func discoveryCAP(id string) cweng.APStatus {
	return cweng.APStatus{ID: id, MeshDevice: true, ConnectedAt: time.Unix(1700000000, 0), GeneralCapabilities: []uint32{0, 1 << 12}}
}

func TestMeshDiscoveryNativeDeadlinesAndRestartedWindow(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	ap := discoveryCAP("02:00:00:00:00:01")
	m.known[ap.ID] = ap
	start := time.Unix(1700000100, 0)
	if err := m.startMeshDiscoveryLocked(context.Background(), start, nil, false); err != nil {
		t.Fatal(err)
	}
	for i, state := range []uint8{0, 1, 2, 5} {
		mac := string(rune('a' + i))
		m.meshDiscovery.Candidates[mac] = &meshDiscoveryCandidate{MAC: mac, State: state}
	}
	m.tickMeshDiscovery(context.Background(), start.Add(119*time.Second))
	if m.meshDiscovery.State != 1 {
		t.Fatal("scan ended early")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(120*time.Second))
	if m.meshDiscovery.State != 2 || m.meshDiscovery.Candidates["a"].State != 4 || m.meshDiscovery.Candidates["b"].State != 1 {
		t.Fatal("native idle/pair timeout staging", m.meshDiscovery)
	}
	m.tickMeshDiscovery(context.Background(), start.Add(149*time.Second))
	if m.meshDiscovery.Candidates["b"].State != 1 {
		t.Fatal("pair grace ended early")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(150*time.Second))
	if m.meshDiscovery.Candidates["b"].State != 3 || m.meshDiscovery.Candidates["c"].State != 2 || m.meshDiscovery.Candidates["d"].State != 5 {
		t.Fatal("pair timeout changed completed/forbidden rows")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(419*time.Second))
	if len(m.meshDiscovery.Candidates) != 4 {
		t.Fatal("cache expired early")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(420*time.Second))
	if m.meshDiscovery.State != 0 || len(m.meshDiscovery.Candidates) != 0 {
		t.Fatal("cache not cleared")
	}
	_ = m.startMeshDiscoveryLocked(context.Background(), start.Add(500*time.Second), nil, false)
	m.tickMeshDiscovery(context.Background(), start.Add(600*time.Second))
	if m.meshDiscovery.State != 1 {
		t.Fatal("old deadlines ended the replacement scan")
	}
	m.stopMeshDiscoveryLocked(context.Background(), false)
	m.tickMeshDiscovery(context.Background(), start.Add(time.Hour))
	if m.meshDiscovery.State != 0 {
		t.Fatal("canceled scan revived")
	}
}

func TestMeshRecoveryWaitAndKnownFormerCAPSelection(t *testing.T) {
	m, e := testController(t)
	f, root := newDeferredAP(t, e)
	root.MeshDevice = true
	root.GeneralCapabilities = []uint32{0, 1 << 12}
	root.SubCapabilities = map[uint16]uint32{44: 2}
	m.config.Mesh = meshFixture()
	m.config.Mesh.AutoAdd = false
	m.known[root.ID] = root
	known, unknown, wrong, denied := "02:00:00:00:00:11", "02:00:00:00:00:12", "02:00:00:00:00:13", "02:00:00:00:00:14"
	other := discoveryCAP("02:00:00:00:00:fe")
	m.known[other.ID] = other
	for _, id := range []string{known, wrong, denied} {
		parent := root.ID
		if id == wrong {
			parent = other.ID
		}
		m.known[id] = cweng.APStatus{ID: id, MeshDevice: true, MeshParent: parent}
	}
	m.config.Mesh.Members = []MeshMemberPolicy{{Parent: root.ID, MAC: denied, Allowed: false}}
	start := time.Unix(1700000100, 0)
	m.startMeshRecoveryLocked(start)
	m.meshConfigure(root)
	m.applyMesh(context.Background(), root, m.snapshot())
	rows := meshWireRecords(t, f, 4)
	if rows[0].Type != 11 || len(rows[0].Value) != 2 || rows[0].Value[1] != 0 {
		t.Fatal("recovery master did not send empty RE list", rows)
	}
	m.tickMeshDiscovery(context.Background(), start.Add(59*time.Second))
	if m.meshDiscovery.State != 0 {
		t.Fatal("recovery wait was shortened")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(60*time.Second))
	rows = meshWireRecords(t, f, 5)
	if rows[4].Type != 0 || string(rows[4].Value) != "\x01" || m.meshDiscovery.State != 1 {
		t.Fatal("recovery did not enter discovery", rows)
	}
	var reports []cweng.MeshDiscovery
	for _, id := range []string{known, unknown, wrong, denied} {
		reports = append(reports, cweng.MeshDiscovery{MAC: id, Parent: root.ID, UplinkType: 2, RSSI: -60})
	}
	m.observeMeshDiscovery(root, reports, nil) // subtype16 present, candidate absent => native router fallback
	m.tickMeshDiscovery(context.Background(), start.Add(61*time.Second))
	rows = meshWireRecords(t, f, 6)
	if rows[5].Type != 2 || len(rows[5].Value) != 8 || rows[5].Value[7] != 0x11 {
		t.Fatal("recovery did not pair only known former-CAP candidate", rows)
	}
	if m.meshDiscovery.Candidates[known].State != 1 || m.meshDiscovery.Candidates[unknown].State != 0 || m.meshDiscovery.Candidates[wrong].State != 0 || m.meshDiscovery.Candidates[denied].State != 0 {
		t.Fatal("recovery broadened membership or former-owner eligibility")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(62*time.Second))
	if rows := meshWireRecords(t, f, 6); len(rows) != 6 {
		t.Fatal("pairing row was repeatedly sent", rows)
	}
	if err := m.registerAPJoin(m.known[known], false); err != nil {
		t.Fatal(err)
	}
	if m.meshDiscovery.Candidates[known].State != 2 {
		t.Fatal("Join did not finish native pairing state")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(180*time.Second))
	if m.meshDiscovery.Recovery || m.meshDiscovery.State != 2 || m.meshDiscovery.Candidates[unknown].State != 4 {
		t.Fatal("recovery did not stop at scan completion")
	}
}

func TestMeshDiscoveryWiredPreferenceWeakReportAndCAPLeave(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	a, b := discoveryCAP("02:00:00:00:00:01"), discoveryCAP("02:00:00:00:00:02")
	m.known[a.ID], m.known[b.ID] = a, b
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	mac := "02:00:00:00:00:11"
	first := cweng.MeshDiscovery{MAC: mac, Parent: a.ID, UplinkType: 2, RSSI: -50}
	m.observeMeshDiscovery(a, []cweng.MeshDiscovery{first}, nil)
	weak := first
	weak.RSSI = -80
	var hw [6]byte
	hw[0], hw[5] = 2, 0x11
	m.observeMeshDiscovery(a, []cweng.MeshDiscovery{weak}, []cweng.MeshOperationStatus{{MAC: hw, Product: 0, Policy: 0}})
	if !m.meshDiscovery.Candidates[mac].Allowed || m.meshDiscovery.Candidates[mac].State != 0 {
		t.Fatal("weaker same-CAP path changed native metadata")
	}
	wired := weak
	wired.UplinkType, wired.RSSI = 1, -90
	m.observeMeshDiscovery(a, []cweng.MeshDiscovery{wired}, nil)
	if got := m.meshDiscovery.Candidates[mac].Links[0]; got.UplinkType != 1 || got.RSSI != -90 {
		t.Fatal("native wired path did not outrank stronger wireless path", got)
	}
	second := first
	second.Parent = b.ID
	m.observeMeshDiscovery(b, []cweng.MeshDiscovery{second}, nil)
	m.dropMeshDiscoveryCAPLocked(a.ID)
	if links := m.meshDiscovery.Candidates[mac].Links; len(links) != 1 || links[0].CAP != b.ID {
		t.Fatal("CAP leave removed another CAP's candidate path", links)
	}
	m.dropMeshDiscoveryCAPLocked(b.ID)
	if len(m.meshDiscovery.Candidates) != 0 || len(m.meshDiscovery.order) != 0 {
		t.Fatal("last CAP leave retained an orphan discovery")
	}
}

func TestMeshDiscoveryHTTPRecoveryFlagAndRuntimeReset(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	m.config.Mesh.Enabled = false
	ap := discoveryCAP("02:00:00:00:00:01")
	m.known[ap.ID] = ap
	w := callManagement(t, m, "POST", "mesh", map[string]any{
		"enabled": true, "auto_add": false, "ssid": "Backhaul", "backhaul_mode": 2, "recover_known": true,
	})
	if w.Code != 202 || !m.meshDiscovery.Recovery || m.meshDiscovery.WaitUntil.IsZero() {
		t.Fatal("enable recovery flag not applied", w.Code, w.Body.String())
	}
	raw, _ := json.Marshal(m.config)
	if strings.Contains(string(raw), "recover_known") || strings.Contains(string(raw), "wait_until") {
		t.Fatal("transient recovery stored as a persistent command")
	}
	if w = callManagement(t, m, "POST", "mesh/discovery", map[string]any{"action": "start"}); w.Code != 202 || m.meshDiscovery.State != 0 {
		t.Fatal("manual trigger bypassed recovery wait", w.Code)
	}
	wait := m.meshDiscovery.WaitUntil
	if w = callManagement(t, m, "POST", "mesh/discovery", map[string]any{"action": "stop"}); w.Code != 202 {
		t.Fatal(w.Code)
	}
	m.tickMeshDiscovery(context.Background(), wait.Add(time.Hour))
	if m.meshDiscovery.State != 0 || m.meshDiscovery.Recovery {
		t.Fatal("stopped wait revived scan")
	}
	w = callManagement(t, m, "POST", "mesh/discovery", map[string]any{"action": "start"})
	if w.Code != 202 || m.meshDiscovery.State != 1 {
		t.Fatal("global scan did not count configured offline CAP", w.Code, w.Body.String())
	}
	if err := m.saveManagementFrom(m.snapshot(), managementRestore); err != nil {
		t.Fatal(err)
	}
	if m.meshDiscovery.State != 0 {
		t.Fatal("configuration restore left an old runtime scan active")
	}
}
