package admin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestMeshDiscoveryOriginalLinkInsertionAndSelection(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	ids := []string{"02:00:00:00:00:01", "02:00:00:00:00:02", "02:00:00:00:00:03", "02:00:00:00:00:04"}
	for _, id := range ids {
		m.known[id] = discoveryCAP(id)
	}
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	mac := "02:00:00:00:00:11"
	report := func(cap int, kind uint8, rssi int8) {
		id := ids[cap-1]
		m.observeMeshDiscovery(m.known[id], []cweng.MeshDiscovery{{MAC: mac, Parent: id, UplinkType: kind, RSSI: rssi}}, nil)
	}
	check := func(want ...int) {
		t.Helper()
		got := []string{}
		for _, link := range m.meshDiscovery.Candidates[mac].Links {
			got = append(got, link.CAP)
		}
		expected := []string{}
		for _, id := range want {
			expected = append(expected, ids[id-1])
		}
		if !reflect.DeepEqual(got, expected) {
			t.Fatal("original4b9528 list order", got, expected)
		}
	}
	report(1, 2, -80)
	report(2, 2, -60)
	report(3, 2, -40)
	check(2, 3, 1) // native execution: not a conventional RSSI-sorted list
	if err := m.selectMeshDiscoveryCAPLocked(mac, ids[1]); err != nil {
		t.Fatal(err)
	}
	report(2, 2, -50)
	check(3, 2, 1)
	if !m.meshDiscovery.Candidates[mac].Links[1].Selected {
		t.Fatal("better same-CAP update lost selection")
	}
	report(4, 1, -90)
	check(3, 2, 4, 1)
	for _, link := range m.meshDiscovery.Candidates[mac].Links {
		if link.Selected {
			t.Fatal("new wired CAP did not clear old manual selections")
		}
	}
	if err := m.selectMeshDiscoveryCAPLocked(mac, ids[0]); err == nil {
		t.Fatal("selection crossed the first wired link")
	}
	for _, id := range []string{ids[2], ids[1]} {
		if err := m.selectMeshDiscoveryCAPLocked(mac, id); err != nil {
			t.Fatal("wireless link before wired entry should be selectable", err)
		}
	}
	links := m.meshDiscovery.Candidates[mac].Links
	if !links[0].Selected || !links[1].Selected {
		t.Fatal("native select helper should preserve earlier selected flags")
	}
	m.meshDiscovery.Candidates[mac].State = 1
	if err := m.selectMeshDiscoveryCAPLocked(mac, ids[2]); err == nil {
		t.Fatal("pairing candidate accepted another selection")
	}
}

func TestMeshDiscoveryPairAllGroupsSelectedCAPsBeforeACK(t *testing.T) {
	m, e := testController(t)
	fa, a := newDeferredAP(t, e)
	fb, b := newDeferredAP(t, e)
	for _, ap := range []*cweng.APStatus{&a, &b} {
		ap.MeshDevice = true
		ap.GeneralCapabilities = []uint32{0, 1 << 12}
		m.known[ap.ID] = *ap
	}
	m.config.Mesh = meshFixture()
	m.config.Mesh.AutoAdd = false
	denied := "02:00:00:00:00:14"
	m.config.Mesh.Members = []MeshMemberPolicy{{Parent: a.ID, MAC: denied, Allowed: false}}
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	for i, id := range []string{"02:00:00:00:00:11", "02:00:00:00:00:12", "02:00:00:00:00:13", denied} {
		m.observeMeshDiscovery(a, []cweng.MeshDiscovery{{MAC: id, Parent: a.ID, UplinkType: 2, RSSI: -50}}, nil)
		if i < 2 {
			m.observeMeshDiscovery(b, []cweng.MeshDiscovery{{MAC: id, Parent: b.ID, UplinkType: 2, RSSI: -60}}, nil)
			w := callManagement(t, m, "POST", "mesh/discovery/select", map[string]any{"mac": id, "cap_ap_id": b.ID})
			if w.Code != 202 {
				t.Fatal(w.Code, w.Body.String())
			}
		}
	}
	entered, release := holdInterleaveACK(t, fb)
	w := callManagement(t, m, "POST", "mesh/discovery/pair", map[string]any{})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result struct {
		Jobs []MeshJob `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Jobs) != 2 || result.Jobs[0].AP != b.ID || result.Jobs[1].AP != a.ID {
		t.Fatal("original CAP grouping/order", w.Body.String(), err)
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("first CAP did not receive pairing")
	}
	// The other CAP receives its group while the first CAP's ACK is held.
	ra, rb := meshWireRecords(t, fa, 1), meshWireRecords(t, fb, 1)
	if ra[0].Type != 2 || binary.BigEndian.Uint16(ra[0].Value) != 1 || rb[0].Type != 2 || binary.BigEndian.Uint16(rb[0].Value) != 2 {
		t.Fatal("wrong pair wire groups", ra, rb)
	}
	if !m.meshAuthorize(b.ID, b.ConnectedAt, "02:00:00:00:00:11", 1) || m.meshDiscovery.Candidates[denied].State != 0 {
		t.Fatal("new candidate not admitted before Join, or explicit denial ignored")
	}
	for _, job := range result.Jobs {
		if job.State != "waiting_report" {
			t.Fatal("submission mistaken for topology result", job)
		}
		for _, id := range job.MACs {
			if m.meshDiscovery.Candidates[id].State != 1 {
				t.Fatal("accepted candidate not marked pairing", id)
			}
		}
	}
	release(packet)
	w = callManagement(t, m, "POST", "mesh/discovery/pair", map[string]any{})
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Jobs) != 0 {
		t.Fatal("already pairing/denied candidates were submitted again", w.Body.String())
	}
	m.stopMeshDiscoveryLocked(context.Background(), false)
	if w := callManagement(t, m, "POST", "mesh/discovery/pair", map[string]any{}); w.Code != 409 {
		t.Fatal("pair-all outside scanning stage", w.Code)
	}
}

func TestMeshDiscoveryPairAllStopsCollectionAtFirstCAPOverflow(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	a, b := discoveryCAP("02:00:00:00:00:01"), discoveryCAP("02:00:00:00:00:02")
	m.known[a.ID], m.known[b.ID] = a, b // configured offline: native sender has no address
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	for i := 0; i < 52; i++ {
		ap := a
		if i == 51 {
			ap = b
		}
		mac := fmt.Sprintf("02:00:00:00:01:%02x", i)
		m.observeMeshDiscovery(ap, []cweng.MeshDiscovery{{MAC: mac, Parent: ap.ID, UplinkType: 2}}, nil)
	}
	jobs, err := m.pairMeshDiscoveriesLocked(context.Background())
	if err != nil || len(jobs) != 1 || len(jobs[0].MACs) != 50 {
		t.Fatal("collector did not stop on its native50-node limit", jobs, err)
	}
	for i := 0; i < 52; i++ {
		mac := fmt.Sprintf("02:00:00:00:01:%02x", i)
		want := uint8(0)
		if i < 50 {
			want = 1
		}
		if m.meshDiscovery.Candidates[mac].State != want {
			t.Fatal("empty destination must succeed; candidates after overflow stay idle", mac)
		}
	}
}

func TestMeshDiscoveryPairAllPersistsBeforeQueueAndContinuesAfterFailure(t *testing.T) {
	m, e := testController(t)
	f, good := newDeferredAP(t, e)
	good.MeshDevice, good.GeneralCapabilities = true, []uint32{0, 1 << 12}
	bad := discoveryCAP("02:00:00:00:00:02")
	bad.Online, bad.State = true, "RUN" // no live reference: queue must fail
	m.known[bad.ID], m.known[good.ID] = bad, good
	m.config.Mesh = meshFixture()
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	for i, ap := range []cweng.APStatus{bad, good} {
		mac := fmt.Sprintf("02:00:00:00:00:%02x", 0x11+i)
		m.observeMeshDiscovery(ap, []cweng.MeshDiscovery{{MAC: mac, Parent: ap.ID, UplinkType: 2}}, nil)
	}
	jobs, err := m.pairMeshDiscoveriesLocked(context.Background())
	if err != nil || len(jobs) != 2 || jobs[0].Error == "" || jobs[1].Error != "" || m.meshDiscovery.Candidates["02:00:00:00:00:11"].State != 0 || m.meshDiscovery.Candidates["02:00:00:00:00:12"].State != 1 {
		t.Fatal("failed CAP prevented later group or advanced failed state", jobs, err)
	}
	meshWireRecords(t, f, 1)
	if err := os.Remove(m.meshJobsPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.meshJobsPath(), 0700); err != nil {
		t.Fatal(err)
	}
	m.meshDiscovery.Candidates["02:00:00:00:00:11"].State = 5
	mac := "02:00:00:00:00:13"
	m.observeMeshDiscovery(good, []cweng.MeshDiscovery{{MAC: mac, Parent: good.ID, UplinkType: 2}}, nil)
	if _, err := m.pairMeshDiscoveriesLocked(context.Background()); err == nil {
		t.Fatal("journal failure was ignored")
	}
	if m.meshDiscovery.Candidates[mac].State != 0 {
		t.Fatal("candidate advanced despite failed durable submission")
	}
	barrier, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(barrier, good.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	if rows := meshWireRecords(t, f, 1); len(rows) != 1 {
		t.Fatal("packet submitted before its journal write", rows)
	}
}

func TestMeshDiscoveryReplacementCAPAndJoinRoleGates(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	a, b := discoveryCAP("02:00:00:00:00:01"), discoveryCAP("02:00:00:00:00:02")
	a.Online, a.State = true, "RUN"
	m.known[a.ID], m.known[b.ID] = a, b
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	mac := "02:00:00:00:00:11"
	for _, ap := range []cweng.APStatus{a, b} {
		m.observeMeshDiscovery(ap, []cweng.MeshDiscovery{{MAC: mac, Parent: ap.ID, UplinkType: 2}}, nil)
	}
	newCAP := a
	newCAP.ConnectedAt = a.ConnectedAt.Add(time.Second)
	m.observeAPState(newCAP)
	if links := m.meshDiscovery.Candidates[mac].Links; len(links) != 1 || links[0].CAP != b.ID {
		t.Fatal("replacement CAP retained an old-connection discovery", links)
	}
	m.observeMeshDiscovery(a, []cweng.MeshDiscovery{{MAC: mac, Parent: a.ID, UplinkType: 1}}, nil)
	if len(m.meshDiscovery.Candidates[mac].Links) != 1 {
		t.Fatal("late old-connection discovery reinserted a link")
	}
	for i, ap := range []cweng.APStatus{
		{}, {MeshDevice: true}, {MeshDevice: true, ProductType: 1}, {MeshDevice: true, ProductType: 3},
		{MeshDevice: true, MeshParent: a.ID}, {ProductType: 1, Encapsulated: true},
		{MeshDevice: true, ProductType: 1, MeshParent: a.ID}, {ProductType: 2},
		{MeshDevice: true, ProductType: 3, MeshParent: a.ID}, {ProductType: 4},
	} {
		ap.ID = mac
		row := m.meshDiscovery.Candidates[mac]
		row.State = 1
		if err := m.registerAPJoin(ap, false); err != nil {
			t.Fatal(err)
		}
		role := roamingRole(ap)
		want := uint8(1)
		if i != 0 && i != 7 && i != 9 {
			want = 2
		}
		if row.State != want {
			t.Fatal("native Join role gate", role, row.State, want)
		}
	}
}

func TestMeshDiscoveryPollLeaveAndReplacementClearOnlyTheirLinks(t *testing.T) {
	m, _ := testController(t)
	m.config.Mesh = meshFixture()
	a, b := discoveryCAP("02:00:00:00:00:01"), discoveryCAP("02:00:00:00:00:02")
	a.Online, b.Online, a.State, b.State = true, true, "RUN", "RUN"
	m.known[a.ID], m.known[b.ID] = a, b
	_ = m.startMeshDiscoveryLocked(context.Background(), time.Now(), nil, false)
	mac := "02:00:00:00:00:11"
	report := func() {
		for _, ap := range []cweng.APStatus{a, b} {
			m.observeMeshDiscovery(ap, []cweng.MeshDiscovery{{MAC: mac, Parent: ap.ID, UplinkType: 2}}, nil)
		}
	}
	report()
	newA := a
	newA.ConnectedAt = a.ConnectedAt.Add(time.Second)
	m.mergeAPSnapshotLocked([]cweng.APStatus{newA, b}, m.apStateSnapshotLocked())
	if links := m.meshDiscovery.Candidates[mac].Links; len(links) != 1 || links[0].CAP != b.ID {
		t.Fatal("poll replacement retained stale links", links)
	}
	a = newA
	report()
	m.mergeAPSnapshotLocked([]cweng.APStatus{a}, m.apStateSnapshotLocked())
	if links := m.meshDiscovery.Candidates[mac].Links; len(links) != 1 || links[0].CAP != a.ID {
		t.Fatal("poll missing-AP cleanup removed the wrong link", links)
	}
	b.Online, b.State = false, "OFFLINE"
	m.meshDiscovery.Candidates[mac].Links = append(m.meshDiscovery.Candidates[mac].Links, meshDiscoveryLink{CAP: b.ID})
	a.MeshParent = b.ID // same connection role1 -> role4, observed by a poll
	before := m.masterPolicyGenerations[a.ID]
	m.mergeAPSnapshotLocked([]cweng.APStatus{a, b}, m.apStateSnapshotLocked())
	if links := m.meshDiscovery.Candidates[mac].Links; len(links) != 1 || links[0].CAP != b.ID || m.masterPolicyGenerations[a.ID] != before+1 {
		t.Fatal("poll role change missed discovery cleanup or policy invalidation", links)
	}
}

func TestMeshDiscoveryRecoveryTimerDoesNotReplayMasterControls(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.MeshDevice, ap.GeneralCapabilities = true, []uint32{0, 1 << 12}
	ap.SubCapabilities = map[uint16]uint32{44: 2}
	m.config.Mesh = meshFixture()
	m.known[ap.ID] = ap
	child := "02:00:00:00:00:11"
	m.known[child] = cweng.APStatus{ID: child, MeshDevice: true, MeshParent: ap.ID}
	m.meshConfigure(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows := meshWireRecords(t, f, 4)
	if rows[0].Type != 11 || binary.BigEndian.Uint16(rows[0].Value) != 1 {
		t.Fatal("normal master did not see known RE list", rows)
	}
	start, generation := time.Unix(1700000100, 0), m.masterPolicyGenerations[ap.ID]
	m.startMeshRecoveryLocked(start)
	m.applyMesh(context.Background(), ap, m.snapshot())
	if m.masterPolicyGenerations[ap.ID] != generation || len(meshWireRecords(t, f, 4)) != 4 {
		t.Fatal("setting recovery manufactured another master callback")
	}
	m.tickMeshDiscovery(context.Background(), start.Add(60*time.Second))
	rows = meshWireRecords(t, f, 5)
	if rows[4].Type != 0 {
		t.Fatal("60s callback did not send only discovery", rows)
	}
	m.masterTimeSyncNeeded(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows = meshWireRecords(t, f, 9)
	if rows[5].Type != 11 || binary.BigEndian.Uint16(rows[5].Value) != 0 {
		t.Fatal("master during recovery missed empty RE list", rows)
	}
	generation = m.masterPolicyGenerations[ap.ID]
	m.tickMeshDiscovery(context.Background(), start.Add(180*time.Second))
	m.applyMesh(context.Background(), ap, m.snapshot())
	if m.meshDiscovery.Recovery || m.masterPolicyGenerations[ap.ID] != generation || len(meshWireRecords(t, f, 9)) != 9 {
		t.Fatal("scan expiry manufactured master/configuration packets")
	}
	m.masterTimeSyncNeeded(ap)
	m.applyMesh(context.Background(), ap, m.snapshot())
	rows = meshWireRecords(t, f, 13)
	if rows[9].Type != 11 || binary.BigEndian.Uint16(rows[9].Value) != 1 {
		t.Fatal("next real master did not sample the new recovery state", rows)
	}
}
