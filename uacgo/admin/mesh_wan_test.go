package admin

import (
	"context"
	"encoding/binary"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func meshWireRecords(t *testing.T, f *deferredAP, count int) []capwap.VendorRecord {
	t.Helper()
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		f.mu.Lock()
		var rows []capwap.VendorRecord
		for _, packet := range f.packets {
			for _, el := range packet.Elements {
				if el.Type != 0x25 || len(el.Value) < 10 || binary.BigEndian.Uint16(el.Value[6:]) != 0x76 {
					continue
				}
				r, err := capwap.ParseVendorList(el.Value[10:])
				if err != nil {
					f.mu.Unlock()
					t.Fatal(err)
				}
				rows = append(rows, r...)
			}
		}
		f.mu.Unlock()
		if len(rows) >= count {
			return rows
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("did not receive %d Mesh commands", count)
	return nil
}

func TestMeshWANMasterOrderPeriodicAndRuntimeNotification(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice = true
	ap.GeneralCapabilities = []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2 | 4}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.config)
	rows := meshWireRecords(t, f, 5)
	for i, typ := range []uint16{11, 21, 14, 23, 24} {
		if rows[i].Type != typ {
			t.Fatal("native Mesh master order", rows)
		}
	}
	if string(rows[4].Value) != "\x02" || meshWANRefreshInterval != 600*time.Second {
		t.Fatal("wrong native WAN initialization/interval", rows[4])
	}
	version := m.config.Version
	m.applyMesh(context.Background(), ap, m.config)
	if got := meshWireRecords(t, f, 5); len(got) != 5 {
		t.Fatal("ordinary reconciliation repeated runtime WAN state", got)
	}
	// The native 600s timer still sends when the global Mesh switch is off.
	m.config.Mesh.Enabled = false
	m.refreshMeshWAN(context.Background())
	rows = meshWireRecords(t, f, 6)
	if rows[5].Type != 24 || string(rows[5].Value) != "\x02" {
		t.Fatal(rows)
	}
	w := callManagement(t, m, "POST", "mesh/wan-status", map[string]any{"wan_status": 1})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	rows = meshWireRecords(t, f, 7)
	if rows[6].Type != 24 || string(rows[6].Value) != "\x01" || m.config.Version != version {
		t.Fatal("WAN notification altered persisted configuration or sent stale data", rows[6])
	}
	for _, in := range []map[string]any{{}, {"wan_status": 4}, {"wan_status": -1}} {
		if w := callManagement(t, m, "POST", "mesh/wan-status", in); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestMeshWANMasterGenerationAndCanceledRefresh(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice = true
	ap.GeneralCapabilities = []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 4}
	m.known[ap.ID] = ap
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.mu.Lock()
	m.invalidateMasterPolicyLocked(ap.ID)
	m.meshWANStatus = 3
	m.mu.Unlock()
	m.applyMeshWAN(ctx, ap, generation)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	m.refreshMeshWAN(canceled)
	f.mu.Lock()
	count := len(f.packets)
	f.mu.Unlock()
	if count != 0 {
		t.Fatal("stale/canceled producer queued WAN state", count)
	}
	ctx, generation, _ = m.masterPolicyContext(context.Background(), ap)
	m.applyMeshWAN(ctx, ap, generation)
	rows := meshWireRecords(t, f, 1)
	if rows[0].Type != 24 || string(rows[0].Value) != "\x03" {
		t.Fatal(rows)
	}
	// A master event in the same connection must replay this runtime value.
	m.mu.Lock()
	m.invalidateMasterPolicyLocked(ap.ID)
	m.mu.Unlock()
	ctx, generation, _ = m.masterPolicyContext(context.Background(), ap)
	m.applyMeshWAN(ctx, ap, generation)
	meshWireRecords(t, f, 2)
	newAP := ap
	newAP.ConnectedAt = ap.ConnectedAt.Add(time.Second)
	m.mu.Lock()
	m.known[ap.ID] = newAP
	m.mu.Unlock()
	m.applyMeshWAN(ctx, ap, generation)
	if got := meshWireRecords(t, f, 2); len(got) != 2 {
		t.Fatal("old connection queued into replacement", got)
	}
}

func TestMeshWANOnlyCAPRolesWithSubCapabilityTwo(t *testing.T) {
	m, _ := testController(t)
	for _, ap := range []cweng.APStatus{
		{ID: "ordinary", Online: true, State: "RUN", GeneralCapabilities: []uint32{0, 1 << 12}, SubCapabilities: map[uint16]uint32{44: 4}},
		{ID: "no-sub2", Online: true, State: "RUN", MeshDevice: true, GeneralCapabilities: []uint32{0, 1 << 12}, SubCapabilities: map[uint16]uint32{44: 2}},
		{ID: "re", Online: true, State: "RUN", MeshDevice: true, MeshParent: "cap", GeneralCapabilities: []uint32{0, 1 << 12}, SubCapabilities: map[uint16]uint32{44: 4}},
		{ID: "sensor", Online: true, State: "RUN", MeshDevice: true, ProductType: 2, GeneralCapabilities: []uint32{0, 1 << 12}, SubCapabilities: map[uint16]uint32{44: 4}},
	} {
		m.mu.Lock()
		m.queueMeshWANLocked(context.Background(), ap, true)
		m.mu.Unlock()
	}
	if len(m.meshWANDispatched) != 0 {
		t.Fatal("WAN addressed a non-CAP or wrong capability", m.meshWANDispatched)
	}
}

func TestMeshDefaultBackhaulAndExplicitImportedByte(t *testing.T) {
	p := meshFixture()
	p.BackhaulMode = 0
	ap := cweng.APStatus{GeneralCapabilities: []uint32{0, 1 << 12}, SubCapabilities: map[uint16]uint32{44: 2}}
	rows, err := capwap.ParseVendorList(meshPolicyElements(p, ap, Config{})[0].Value[10:])
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Type == 23 {
			if string(r.Value) != "\x00" || p.BackhaulMode != 0 || meshBackhaulMode(nil) != 1 {
				t.Fatal("explicit native mode changed or wrong default", r)
			}
			return
		}
	}
	t.Fatal("no backhaul mode")
}

func TestMeshPasswordEditDoesNotReconfigureWirelessBackhaul(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice = true
	ap.GeneralCapabilities = []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	meshWireRecords(t, f, 4)
	w := callManagement(t, m, "POST", "mesh", map[string]any{
		"enabled": true, "auto_add": true, "ssid": "Backhaul", "backhaul_mode": 2, "web_password": "Changed1234",
	})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows := meshWireRecords(t, f, 6)
	if len(rows) != 6 || rows[4].Type != 15 || rows[5].Type != 23 {
		t.Fatal("setter should send changed password and its explicit mode, without master replay", rows)
	}
	for _, r := range rows {
		if r.Type == 10 {
			t.Fatal("password-only edit reset backhaul credentials", rows)
		}
	}
	// The same runtime backhaul edit is relayed by the CAP, not sent
	// directly to its RE. Its Config Status response still carries both.
	ap.MeshParent = "02:00:00:00:00:fe"
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	configured := m.meshConfigure(ap)
	configRows, err := capwap.ParseVendorList(configured[0].Value[10:])
	if err != nil || len(configRows) != 2 || configRows[0].Type != 15 || configRows[1].Type != 10 {
		t.Fatal("RE lost its Config Status credentials", configRows, err)
	}
	w = callManagement(t, m, "POST", "mesh", map[string]any{
		"enabled": true, "auto_add": true, "ssid": "NewBackhaul", "backhaul_mode": 2,
	})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows = meshWireRecords(t, f, 8)
	if len(rows) != 8 || rows[6].Type != 14 || rows[7].Type != 23 {
		t.Fatal("RE received CAP controls or direct runtime credentials", rows[6:])
	}
}

func TestMeshConfigStatusRoleGates(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	for _, ap := range []cweng.APStatus{
		{ID: "ordinary"},
		{ID: "router", MeshDevice: true, Encapsulated: true, ProductType: 1},
		{ID: "sensor", MeshDevice: true, ProductType: 2},
	} {
		if els := m.meshConfigure(ap); len(els) != 0 || m.meshCredentialVersions[ap.ID] != "" {
			t.Fatal("non-Mesh Config role received credentials", ap, els)
		}
	}
}

func TestMeshKnownCandidateQueryUsesNativeKindAndAutomaticPolicy(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	m.config.Mesh.AutoAdd = false
	m.config.Mesh.Members = []MeshMemberPolicy{}
	parent, child := "02:00:00:00:00:01", "02:00:00:00:00:02"
	epoch := time.Now()
	m.known[parent] = cweng.APStatus{ID: parent, ConnectedAt: epoch}
	m.known[child] = cweng.APStatus{ID: child, MeshParent: "02:00:00:00:00:fe"}
	if !m.meshAuthorize(parent, epoch, child, 1) || m.meshAuthorize(parent, epoch, child, 0) || m.meshAuthorize(parent, epoch, child, 7) {
		t.Fatal("known kind1 candidate could not move between CAPs, or unrelated kind allowed")
	}
	m.config.Mesh.AutoAdd = true
	if !m.meshAuthorize(parent, epoch, child, 7) || m.meshAuthorize(parent, epoch, "02:00:00:00:00:03", 1) {
		t.Fatal("automatic roaming has a made-up kind bound or admits unknown identities")
	}
	m.config.Mesh.Members = []MeshMemberPolicy{{Parent: parent, MAC: child, Allowed: false}}
	if m.meshAuthorize(parent, epoch, child, 1) {
		t.Fatal("runtime eligibility overrode explicit standalone denial")
	}
}

func TestMeshRouterAndXVRMainRolesFollowGlobalEnable(t *testing.T) {
	off := false
	p := meshFixture()
	for _, product := range []uint8{0, 1, 3} {
		ap := cweng.APStatus{ID: "ap", MeshDevice: true, ProductType: product}
		cfg := Config{APProfiles: []APProfile{{AP: ap.ID, Options: APOptions{Mesh: &off}}}}
		if got := meshPolicyEnabled(p, ap, cfg); got != (product != 0) {
			t.Fatal("native CAP-router/XVR switch override", product, got)
		}
		cfg.RetiredAPs = []string{ap.ID}
		if meshPolicyEnabled(p, ap, cfg) {
			t.Fatal("retired identity re-enabled")
		}
	}
}

func TestMeshRoleChangeInvalidatesPendingCAPBatch(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice = true
	ap.GeneralCapabilities = []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	m.meshConfigure(ap)
	oldContext, _, _ := m.masterPolicyContext(context.Background(), ap)
	entered, release := holdInterleaveACK(t, f)
	done := make(chan struct{})
	go func() { defer close(done); m.applyMesh(context.Background(), ap, m.snapshot()) }()
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-time.After(time.Second):
		t.Fatal("CAP membership never reached the AP")
	}
	child := ap
	child.MeshParent = "02:00:00:00:00:fe"
	m.observeAPState(child)
	release(first)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("old CAP batch stuck after role change")
	}
	// Native sender calls submit the entire callback before any ACK.
	// Role changes cannot retract those immutable accepted FIFO entries.
	if rows := meshWireRecords(t, f, 4); len(rows) != 4 || rows[0].Type != 11 || rows[1].Type != 21 {
		t.Fatal("accepted CAP callback was lost or reordered", rows)
	}
	m.applyMesh(oldContext, ap, m.snapshot())
	m.applyMesh(context.Background(), child, m.snapshot())
	rows := meshWireRecords(t, f, 6)
	if len(rows) != 6 || rows[4].Type != 14 || rows[5].Type != 23 {
		t.Fatal("same-connection role change retained old desired cache", rows)
	}
}
