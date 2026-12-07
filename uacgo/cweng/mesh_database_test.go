package cweng

import (
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestMeshIdentityImportCannotSuppressPendingJoinOrBypassDeletion(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	connection := time.Now()
	identity := APStatus{ID: "02:00:00:00:00:31", ConnectedAt: connection.Add(time.Hour), InventoryOnly: true}
	e.RestoreMeshInventory([]APStatus{identity})
	olderIdentity := identity
	olderIdentity.ConnectedAt = connection.Add(time.Minute)
	e.RestoreMeshInventory([]APStatus{olderIdentity})
	if !e.meshInventory()[0].AP.ConnectedAt.Equal(identity.ConnectedAt) {
		t.Fatal("older identity image overwrote a newer import")
	}
	actual := APStatus{ID: identity.ID, ConnectedAt: connection, Online: true, State: "RUN"}
	e.rememberMeshAP(actual, true)
	rows := e.meshInventory()
	if len(rows) != 1 || rows[0].AP.InventoryOnly || !rows[0].AP.Online || !rows[0].AP.ConnectedAt.Equal(connection) || !e.meshChildRunning([6]byte{2, 0, 0, 0, 0, 0x31}) {
		t.Fatal("import generation hid a real connection that started earlier", rows)
	}
	stale := actual
	stale.ConnectedAt, stale.Online = connection.Add(-time.Second), false
	e.rememberMeshAP(stale, true)
	if !e.meshInventory()[0].AP.Online {
		t.Fatal("identity exception weakened real-session ordering")
	}
	if !e.BeginAPDatabaseDelete(actual) || !e.ForgetAPDatabase(actual) {
		t.Fatal("actual connection could not be removed")
	}
	e.RestoreMeshInventory([]APStatus{identity})
	e.rememberMeshAP(actual, true)
	if e.meshInventory()[0].AP.Online || !e.meshInventory()[0].AP.InventoryOnly {
		t.Fatal("pre-delete report bypassed cutoff through identity import")
	}
	actual.ConnectedAt = connection.Add(time.Nanosecond)
	e.rememberMeshAP(actual, true)
	if !e.meshInventory()[0].AP.Online || e.meshInventory()[0].AP.InventoryOnly {
		t.Fatal("post-delete fresh Join was hidden by an import timestamp")
	}
}

func TestMeshOrphanRFObservationSurvivesLateSameSessionState(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.MAC, s.apEntry.MeshDevice, s.apEntry.MeshParent = "02:00:00:00:00:61", true, "02:00:00:00:00:62"
	ap := s.statusLocked()
	e.observeSessionState(ap)
	e.meshMu.Lock()
	row := e.meshAPs[ap.ID]
	row.Orphan, row.Parent, row.Root = true, "", ""
	e.meshAPs[ap.ID] = row
	e.meshMu.Unlock()
	var callback APStatus
	e.OnAPState = func(value APStatus) { callback = value }
	e.observeSessionState(ap)
	if !callback.MeshOrphan || callback.MeshParent != ap.MeshParent {
		t.Fatal("late state erased the owner-clear fact or rewrote Join identity", callback)
	}
	if views := e.APs(); len(views) != 1 || !views[0].MeshOrphan {
		t.Fatal("inventory and state callback disagree about RF ownership", views)
	}
	stale := ap
	stale.ConnectedAt = stale.ConnectedAt.Add(-time.Second)
	if e.meshRadioObservation(stale).MeshOrphan {
		t.Fatal("older connection borrowed the current connection's orphan fact")
	}
	s.Created = s.Created.Add(time.Second)
	e.observeSessionState(s.statusLocked())
	if callback.MeshOrphan {
		t.Fatal("new accepted connection retained the old orphan flag")
	}
}

func TestMeshKnownRunningChildRemainsVisibleWhileItsCallbackOwnsLock(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:09"
	e.observeSessionState(s.statusLocked())
	s.mu.Lock()
	defer s.mu.Unlock()
	if !e.meshChildRunning([6]byte{2, 0, 0, 0, 0, 9}) {
		t.Fatal("live child disappeared because its session callback held the mutex")
	}
}

func TestMeshPolicySurvivesConnectionReplacement(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:09"
	e.rememberMeshAP(s.statusLocked(), false)
	e.rememberMeshPolicy(s, 0xf0, 0x20)
	other := newSession(&net.UDPAddr{}, e.acData)
	other.apEntry = &APEntry{MAC: s.apEntry.MAC}
	e.restoreMeshPolicy(other)
	if other.meshPolicyMask != 0xf0 || other.meshPolicy != 0x20 {
		t.Fatal("Mesh policy tied to dead CAPWAP connection")
	}
	// The persisted AP status is the standalone counterpart of the vendor
	// AP DB fields. Restart must restore policy, not just the MAC/parent.
	e.RestoreMeshInventory([]APStatus{{ID: "02:00:00:00:00:08", MeshPolicyMask: 0x3f, MeshPolicy: 0x19}})
	restored := newSession(&net.UDPAddr{}, e.acData)
	restored.apEntry = &APEntry{MAC: "02:00:00:00:00:08"}
	e.restoreMeshPolicy(restored)
	if restored.meshPolicyMask != 0x3f || restored.meshPolicy != 0x19 {
		t.Fatal("restart discarded persisted Mesh policy")
	}
}

func TestMeshCAPChangeQueuesDeleteThenAddAtRealOwners(t *testing.T) {
	e, a, sent := requestTestSession(t)
	a.apEntry.MAC = "02:00:00:00:00:01"
	a.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	b := newSession(&net.UDPAddr{Port: 12001}, e.acData)
	b.State = StateRun
	b.apEntry = &APEntry{MAC: "02:00:00:00:00:02", GeneralCapabilities: []uint32{1 << 11, 1 << 12}}
	e.sessions[b.Addr.String()] = b
	e.observeSessionState(a.statusLocked())
	e.observeSessionState(b.statusLocked())
	child := APStatus{ID: "02:00:00:00:00:09", MeshParent: a.apEntry.MAC, ConnectedAt: time.Now()}
	e.rememberMeshAP(child, true)
	child.MeshParent = b.apEntry.MAC
	child.ConnectedAt = child.ConnectedAt.Add(time.Second)
	e.rememberMeshAP(child, true)
	seen := map[uint16]bool{}
	for i := 0; i < 2; i++ {
		select {
		case p := <-sent:
			rows, err := capwap.ParseVendorList(p.Elements[0].Value[10:])
			if err != nil || len(rows) != 1 || len(rows[0].Value) != 8 || rows[0].Value[7] != 9 {
				t.Fatal("wrong CAP membership message", rows, err)
			}
			seen[rows[0].Type] = true
			var owner *Session
			if rows[0].Type == 19 {
				owner = a
			} else if rows[0].Type == 8 {
				owner = b
			} else {
				t.Fatal("wrong reoperation type")
			}
			ack, _ := capwap.NewParsedPacket(8)
			ack.Control.SeqNum = p.Control.SeqNum
			ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
			e.handleSessionPacket(owner, ack, ack.Assemble())
		case <-time.After(time.Second):
			t.Fatal("CAP ownership change did not notify both controllers")
		}
	}
	if !seen[19] || !seen[8] || len(e.meshChildrenFor(a.apEntry.MAC)) != 0 || len(e.meshChildrenFor(b.apEntry.MAC)) != 1 {
		t.Fatal("old parent retained moved child")
	}
	// A late leave from the replaced connection cannot undo the new owner.
	child.MeshParent = a.apEntry.MAC
	child.ConnectedAt = child.ConnectedAt.Add(-time.Second)
	e.rememberMeshAP(child, true)
	if len(e.meshChildrenFor(b.apEntry.MAC)) != 1 {
		t.Fatal("old epoch changed new ownership")
	}
}

func TestMeshMovingAnREDoesNotMigrateItsChildrenToAnotherCAP(t *testing.T) {
	e, _, _ := requestTestSession(t)
	e.RestoreMeshInventory([]APStatus{{ID: "cap-a"}, {ID: "cap-b"}, {ID: "re", MeshParent: "cap-a"}, {ID: "leaf", MeshParent: "cap-a"}})
	e.meshMu.Lock()
	leaf := e.meshAPs["leaf"]
	leaf.Parent = "re"
	e.meshAPs["leaf"] = leaf
	e.meshMu.Unlock()
	e.rememberMeshAP(APStatus{ID: "re", MeshParent: "cap-b", ConnectedAt: time.Now()}, true)
	for _, row := range e.meshInventory() {
		if row.AP.ID == "leaf" && (row.Parent != "cap-a" || row.Root != "cap-a") {
			t.Fatal("RE ownership change dragged descendants across CAPs", row)
		}
	}
}

func TestMeshCAPBecomingREDisconnectsDescendantsAndRejectsLateState(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:09"
	s.apEntry.MeshParent = "old-cap"
	e.RestoreMeshInventory([]APStatus{{ID: "old-cap"}, {ID: "new-cap"}})
	e.observeSessionState(s.statusLocked())
	e.rememberMeshAP(APStatus{ID: "old-cap", MeshParent: "new-cap", ConnectedAt: time.Now()}, true)
	select {
	case <-s.closed:
	case <-time.After(time.Second):
		t.Fatal("role change left descendant's old session active")
	}
	late := APStatus{ID: s.apEntry.MAC, MeshParent: "old-cap", Online: true, ConnectedAt: s.Created}
	e.rememberMeshAP(late, true)
	if e.meshChildRunning([6]byte{2, 0, 0, 0, 0, 9}) {
		t.Fatal("late callback revived detached session")
	}
	late.ConnectedAt = late.ConnectedAt.Add(time.Second)
	late.MeshParent = "new-cap"
	e.rememberMeshAP(late, true)
	if !e.meshChildRunning([6]byte{2, 0, 0, 0, 0, 9}) {
		t.Fatal("fresh authenticated epoch could not rejoin")
	}
}

func TestMeshTemporaryRoamingTimerRestoresOffAndRejectsOldGeneration(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:01"
	s.apEntry.MeshDevice = true
	s.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	e.rememberMeshAP(s.statusLocked(), false)
	e.MeshAutoSwitch = func() bool { return false }
	e.startMeshTemporaryRoaming(s.apEntry.MAC)
	p := <-sent
	rows, err := capwap.ParseVendorList(p.Elements[0].Value[10:])
	if err != nil || rows[0].Type != 14 || rows[0].Value[0] != 1 {
		t.Fatal(rows, err)
	}
	ackQueued(t, e, s, p)
	e.meshMu.Lock()
	generation := e.meshRoamGeneration[s.apEntry.MAC]
	e.meshRoamTimers[s.apEntry.MAC].Stop()
	e.meshMu.Unlock()
	e.finishMeshTemporaryRoaming(s.apEntry.MAC, generation-1)
	if !e.MeshTemporaryRoaming(s.apEntry.MAC) {
		t.Fatal("old timer closed the current roaming window")
	}
	e.finishMeshTemporaryRoaming(s.apEntry.MAC, generation)
	select {
	case p = <-sent:
	case <-time.After(time.Second):
		t.Fatal("temporary roaming not restored")
	}
	rows, err = capwap.ParseVendorList(p.Elements[0].Value[10:])
	if err != nil || rows[0].Type != 14 || rows[0].Value[0] != 0 || e.MeshTemporaryRoaming(s.apEntry.MAC) {
		t.Fatal(rows, err)
	}
	ackQueued(t, e, s, p)
}
