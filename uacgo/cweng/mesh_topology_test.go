package cweng

import (
	"encoding/binary"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestMeshTopologyKeepsCAPOwnershipAndPublishesOrderedPAPMoves(t *testing.T) {
	e, owner, _ := requestTestSession(t)
	owner.apEntry.MAC = "02:00:00:00:00:01"
	e.MeshSettings = func(APStatus) (bool, bool) { return true, true }
	capID := owner.apEntry.MAC
	connection := time.Now()
	e.rememberMeshAP(owner.statusLocked(), false)
	for i := byte(2); i <= 5; i++ {
		e.rememberMeshAP(APStatus{ID: net.HardwareAddr([]byte{2, 0, 0, 0, 0, i}).String(), EntryID: uint32(i), MeshParent: capID, ConnectedAt: connection}, false)
	}
	report := func(id, parent byte, rate uint32) {
		t.Helper()
		node := meshTestNode(id)
		node[37] = parent
		binary.BigEndian.PutUint32(node[28:], rate)
		req, _ := capwap.NewParsedPacket(9)
		rsp, _ := capwap.NewParsedPacket(10)
		req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 7, Value: append([]byte{0, 0, 1}, node...)}})}
		if !e.meshTopologyReport(&Ctx{Session: owner}, req, rsp) {
			t.Fatal("topology listener stopped processing")
		}
	}
	view := func(id byte) APStatus {
		t.Helper()
		key := net.HardwareAddr([]byte{2, 0, 0, 0, 0, id}).String()
		for _, ap := range e.MeshTopologySnapshot() {
			if ap.ID == key {
				return ap
			}
		}
		t.Fatal("missing Mesh row", id)
		return APStatus{}
	}
	report(4, 2, 100)
	first := view(4)
	report(5, 2, 200)
	second := view(5)
	report(4, 3, 1000)
	report(4, 2, 100)
	last := view(4)
	if !last.MeshPAPKnown || last.MeshPAP != first.MeshPAP || last.MeshParent != capID || first.MeshPAPVersion == 0 || second.MeshPAPVersion <= first.MeshPAPVersion || last.MeshPAPVersion <= second.MeshPAPVersion {
		t.Fatal("CAP/PAP separation or move-away-and-back insertion order lost", first, second, last)
	}
	report(4, 2, 123)
	if same := view(4); same.MeshPAPVersion != last.MeshPAPVersion {
		t.Fatal("metadata-only report reordered native child list", same)
	}
	// Native add(..., update=0) for an existing entry does not replace PAP.
	e.rememberMeshAP(APStatus{ID: last.ID, EntryID: last.EntryID, MeshParent: capID, ConnectedAt: connection.Add(time.Second)}, true)
	rejoined := view(4)
	if rejoined.MeshPAP != last.MeshPAP || rejoined.MeshPAPVersion != last.MeshPAPVersion {
		t.Fatal("ordinary rejoin erased the physical topology", rejoined, last)
	}
	observed := e.meshRadioObservation(APStatus{ID: last.ID, EntryID: last.EntryID, ConnectedAt: rejoined.ConnectedAt})
	if !observed.MeshPAPKnown || observed.MeshPAP != last.MeshPAP {
		t.Fatal("AP observations omitted the current PAP", observed)
	}
	// Deleting an intermediate RE appends its children at the CAP in
	// their existing physical list order (V4 mesh_db_ap_entry_delete).
	report(5, 3, 500)
	report(4, 3, 400)
	if !e.ForgetAPDatabase(view(3)) {
		t.Fatal("intermediate RE deletion rejected")
	}
	a, b := view(5), view(4)
	if a.MeshPAP != capID || b.MeshPAP != capID || a.MeshPAPVersion >= b.MeshPAPVersion || a.MeshParent != capID || b.MeshParent != capID {
		t.Fatal("deleting RE changed child CAP or reversed native reattachment", a, b)
	}
	// A fresh native DB, unlike ordinary rejoin, rebuilds PAP from CAP.
	e2, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e2.Close() })
	e2.RestoreMeshInventory([]APStatus{rejoined})
	if rows := e2.MeshTopologySnapshot(); len(rows) != 1 || rows[0].MeshPAP != capID {
		t.Fatal("restart replayed a telemetry PAP as durable ownership", rows)
	}
}
