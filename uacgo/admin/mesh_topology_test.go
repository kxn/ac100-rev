package admin

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestRegionMeshPreorderMatchesOriginalPhysicalPAPUpdates(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-mesh-topology-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var oracle struct {
		Rows []struct {
			Before  []int
			Results []struct {
				Node, CAP, PAP int
				Update         int
				Preorder       []int
				Parents        map[string]int
			}
		}
	}
	if err = json.Unmarshal(raw, &oracle); err != nil || len(oracle.Rows) != 8 {
		t.Fatal("missing original PAP DB/traversal evidence", err)
	}
	for i, row := range oracle.Rows {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			m, _ := testController(t)
			for id := 1; id <= 5; id++ {
				ap := cweng.APStatus{ID: fmt.Sprint(id), EntryID: uint32(id), ConnectedAt: time.Unix(1, 0)}
				if id == 1 {
					ap = frequencyRoleAP(1, ap, "")
				} else {
					ap = frequencyRoleAP(4, ap, "1")
				}
				ap.MeshPAPKnown = true
				ap.MeshPAP = map[int]string{1: "", 2: "1", 3: "1", 4: "2", 5: "3"}[id]
				m.known[ap.ID] = ap
				m.config.APProfiles = append(m.config.APProfiles, APProfile{AP: ap.ID})
			}
			preorder := func() []int {
				var ids []int
				for _, ap := range m.regionDescendantsLocked("1") {
					ids = append(ids, int(ap.EntryID))
				}
				return ids
			}
			if got := preorder(); !reflect.DeepEqual(got, row.Before) {
				t.Fatal("initial physical tree differs", got, row.Before)
			}
			var version uint64
			for _, change := range row.Results {
				ap := m.known[fmt.Sprint(change.Node)]
				if change.Update == -1 {
					delete(m.known, ap.ID)
					for _, id := range m.regionMeshOrder.Children[ap.ID] {
						parent := change.Parents[id]
						child := m.known[id]
						if child.MeshPAP != fmt.Sprint(parent) && id != "1" {
							version++
							child.MeshPAP, child.MeshPAPVersion = fmt.Sprint(parent), version
							m.known[id] = child
						}
					}
				} else if change.Update != 0 && ap.MeshPAP != fmt.Sprint(change.PAP) {
					version++
					ap.MeshPAP, ap.MeshPAPVersion = fmt.Sprint(change.PAP), version
					m.known[ap.ID] = ap
				}
				if got := preorder(); !reflect.DeepEqual(got, change.Preorder) || ap.MeshParent != fmt.Sprint(change.CAP) {
					t.Fatal("physical PAP traversal changed CAP ownership", change, got, ap)
				}
			}
		})
	}
}

func TestMeshStartupRebuildsPAPInNativeGroupOrder(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Groups: []APGroup{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}}, APProfiles: []APProfile{{AP: "three", Group: "b"}, {AP: "cap", Group: "b"}, {AP: "two", Group: "a"}, {AP: "four"}}}
	known := map[string]cweng.APStatus{}
	for id, number := range map[string]uint32{"cap": 10, "two": 2, "three": 3, "four": 4} {
		ap := cweng.APStatus{ID: id, EntryID: number, ConnectedAt: time.Unix(100, 0), MeshPAP: "two", MeshPAPKnown: true, MeshPAPVersion: 99}
		if id == "cap" {
			ap = frequencyRoleAP(1, ap, "")
		} else {
			ap = frequencyRoleAP(4, ap, "cap")
		}
		known[id] = ap
	}
	if err := atomicJSON(filepath.Join(dir, "controller.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(filepath.Join(dir, "known-aps.json"), known); err != nil {
		t.Fatal(err)
	}
	m, _ := meshRestoreManager(t, dir)
	m.mu.Lock()
	rows := m.regionDescendantsLocked("cap")
	m.mu.Unlock()
	var got []string
	for _, ap := range rows {
		got = append(got, ap.ID)
		if !ap.MeshPAPKnown || ap.MeshPAP != "cap" {
			t.Fatal("startup retained telemetry PAP instead of AP-manager CAP", ap)
		}
	}
	if !reflect.DeepEqual(got, []string{"four", "two", "three"}) {
		t.Fatal("Mesh startup used map/ID order instead of group/member order", got)
	}
}

func TestRegionMeshUsesCurrentPAPReportsBeforeInventoryPolling(t *testing.T) {
	m, e := testController(t)
	f, root := newDeferredAP(t, e)
	root = frequencyRoleAP(1, root, "")
	aps := []cweng.APStatus{root}
	ids := map[byte]string{1: root.ID}
	for id := byte(2); id <= 5; id++ {
		mac := net.HardwareAddr([]byte{2, 0, 0, 0, 0, id}).String()
		ids[id] = mac
		aps = append(aps, frequencyRoleAP(4, cweng.APStatus{ID: mac, EntryID: uint32(id), ConnectedAt: root.ConnectedAt}, root.ID))
	}
	e.RestoreMeshInventory(aps)
	m.mu.Lock()
	m.config.Mesh = &MeshConfig{Enabled: true}
	for _, ap := range aps {
		m.known[ap.ID] = ap
		m.config.APProfiles = append(m.config.APProfiles, APProfile{AP: ap.ID})
	}
	m.syncRegionMeshOrderLocked()
	m.mu.Unlock()
	seq := byte(73)
	report := func(id, parent byte) {
		t.Helper()
		node := make([]byte, 38)
		mac, _ := net.ParseMAC(ids[id])
		pap, _ := net.ParseMAC(ids[parent])
		copy(node, mac)
		copy(node[32:], pap)
		packet, _ := capwap.NewParsedPacket(9)
		packet.Control.SeqNum = seq
		seq++
		packet.Elements = []capwap.Element{meshSetting(capwap.VendorRecord{Type: 7, Value: append([]byte{0, 0, 1}, node...)})}
		if _, err := f.conn.Write(packet.Assemble()); err != nil {
			t.Fatal(err)
		}
		deadline := time.NewTimer(time.Second)
		defer deadline.Stop()
		for {
			select {
			case reply := <-f.responses:
				if reply.Control.MsgType == 10 && reply.Control.SeqNum == packet.Control.SeqNum {
					return
				}
			case <-deadline.C:
				t.Fatal("loopback topology report did not complete")
			}
		}
	}
	assertOrder := func(want []byte) {
		t.Helper()
		m.mu.Lock()
		rows := m.regionDescendantsLocked(root.ID)
		m.mu.Unlock()
		var got []byte
		for _, ap := range rows {
			if ap.MeshParent != root.ID {
				t.Fatal("PAP report changed management CAP", ap)
			}
			got = append(got, byte(ap.EntryID))
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatal("region producer did not read current physical Mesh tree", got, want)
		}
	}
	report(4, 2)
	report(5, 3)
	assertOrder([]byte{2, 4, 3, 5})
	report(4, 3)
	assertOrder([]byte{2, 3, 5, 4})
	// Both changes occur before the next Manager observation. The final
	// PAP is unchanged but native sibling insertion order has changed.
	report(5, 2)
	report(5, 3)
	assertOrder([]byte{2, 3, 4, 5})
	// Native child-list traversal uses the Mesh DB, without an RD DB
	// predicate. A frozen RF profile cannot remove a physical Mesh node.
	m.mu.Lock()
	m.config.MeshRadioState = append(m.config.MeshRadioState, MeshRadioState{AP: ids[4], Radio: 1, Detached: true, Parent: root.ID})
	m.mu.Unlock()
	assertOrder([]byte{2, 3, 4, 5})
	if !e.ForgetAPDatabase(root) {
		t.Fatal("CAP removal rejected")
	}
	m.mu.Lock()
	rows := m.regionDescendantsLocked(root.ID)
	consumedOrphan := m.known[ids[2]].MeshOrphan
	m.mu.Unlock()
	if len(rows) != 0 || consumedOrphan {
		t.Fatal("tree lookup ignored native orphan or consumed the lifecycle RF-freeze transition", rows, consumedOrphan)
	}
}
