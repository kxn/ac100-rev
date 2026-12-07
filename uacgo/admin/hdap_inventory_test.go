package admin

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func hdapJoinOptions(mac, peer, parent string, model bool) func(*capwap.ParsedPacket) {
	return func(p *capwap.ParsedPacket) {
		own, _ := net.ParseMAC(mac)
		other, _ := net.ParseMAC(peer)
		board := binary.BigEndian.AppendUint32([]byte{0, 0, 0, 0, 0, 0, 0, 4}, 123)
		board = append(board, 0, 4, 0, 6)
		board = append(board, own...)
		board = append(board, 0, 7, 0, 6)
		board = append(board, other...)
		board = append(board, 0, 8, 0, 4)
		direction := uint32(1)
		if mac > peer {
			direction = 2
		}
		board = binary.BigEndian.AppendUint32(board, direction)
		p.Elements = append(p.Elements, capwap.Element{Type: 0x26, Value: board})
		meta := make([]byte, 16)
		binary.BigEndian.PutUint32(meta[4:], 123)
		meta[15] = 3
		meta = append(meta, 1, byte(len("HDAPTest")))
		meta = append(meta, []byte("HDAPTest")...)
		meta = append(meta, 6, 1, boolean(model))
		meta = append(meta, 5, 1, 1)
		if parent != "" {
			meta[15]++
			meta = append(meta, 12, 1, 1)
			root, _ := net.ParseMAC(parent)
			p.Elements = append(p.Elements, meshSetting(capwap.VendorRecord{Type: 16, Value: append([]byte{1}, root...)}))
			p.Elements = append(p.Elements, capwap.Element{Type: 0x32, Value: []byte{0, 0, 8, 0, 0, 0, 16, 0}})
		}
		p.Elements = append(p.Elements, privateSetting(0x51, meta))
	}
}

func TestHDAPPairCreationOrdersBothCallbacksAndRestoresOfflinePeer(t *testing.T) {
	for _, upperFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "lower_first", true: "upper_first"}[upperFirst], func(t *testing.T) {
			e, err := cweng.NewEngine(0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { e.Close() })
			e.Register(3, 1, "test-join", func(_ *cweng.Ctx, _, rsp *capwap.ParsedPacket) bool {
				rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
				return true
			})
			m, err := New(e, cweng.NewClientTable(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			low, high := "02:00:00:00:00:21", "02:00:00:00:00:23"
			on := true
			m.mu.Lock()
			m.config.Templates = []APTemplate{{ID: "hdap", Name: "ModelDefault", ModelID: 123, ApplyOnJoin: true, Options: APOptions{LED: &on, Trunk: &on}}}
			m.mu.Unlock()
			var mu sync.Mutex
			var callbacks []string
			original := e.OnAPJoin
			e.OnAPJoin = func(ap cweng.APStatus, first bool) error {
				// Upsert owns inventoryMu during these callbacks. Native
				// listeners can already find both newly committed records.
				if len(m.identities) != 2 || m.identities[low].HDAP == nil || m.identities[high].HDAP == nil {
					t.Error("creation listener ran before both identities existed")
				}
				mu.Lock()
				callbacks = append(callbacks, ap.ID)
				mu.Unlock()
				return original(ap, first)
			}
			go e.Run()
			own, peer := low, high
			if upperFirst {
				own, peer = high, low
			}
			_, live := newDeferredAP(t, e, hdapJoinOptions(own, peer, "", true))
			mu.Lock()
			if strings.Join(callbacks, ",") != low+","+high {
				t.Fatal("HDAP creation callbacks were not in native MAC order", callbacks)
			}
			mu.Unlock()
			m.inventoryMu.Lock()
			lowRow, highRow := m.identities[low], m.identities[high]
			m.inventoryMu.Unlock()
			if lowRow.ID != 0 || highRow.ID != 1 || lowRow.HDAP == nil || highRow.HDAP == nil || *lowRow.HDAP.HDAPPeerID != 1 || *highRow.HDAP.HDAPPeerID != 0 || len(e.APs()) != 1 {
				t.Fatal("wrong paired identities or synthetic peer transport", lowRow, highRow)
			}
			if live.ID != own || live.HDAPPeerID == nil || *live.HDAPPeerID != m.identities[peer].ID {
				t.Fatal("upper-first Join returned the wrong physical identity", live)
			}
			m.mu.Lock()
			profiles := map[string]APProfile{}
			for _, p := range m.config.APProfiles {
				profiles[p.AP] = p
			}
			peerKnown := m.known[peer]
			m.mu.Unlock()
			if profiles[low].Name != "ModelDefault-0000_01" || profiles[high].Name != "ModelDefault-0000_02" || profiles[low].Options.LED == nil || profiles[low].Options.Trunk == nil || profiles[high].Options.LED != nil || profiles[high].Options.Trunk != nil || peerKnown.Online {
				t.Fatal("native names, upper-half unset fields or offline peer were lost", profiles, peerKnown)
			}
			e.Close()
			// The paired identity image is committed before known-aps.
			// Simulate a stop between those two file writes.
			if err := os.Remove(filepath.Join(filepath.Dir(m.path), "known-aps.json")); err != nil {
				t.Fatal(err)
			}
			restored, nextEngine := meshRestoreManager(t, filepath.Dir(m.path))
			if len(restored.known) != 2 || len(nextEngine.APs()) != 0 || restored.known[low].Online || restored.known[high].Online || restored.known[high].HDAPPeerID == nil || *restored.known[high].HDAPPeerID != lowRow.ID {
				t.Fatal("restart did not restore both offline identities independently of sessions", restored.known)
			}
		})
	}
}

func TestHDAPPeerJoinReusesBothIDsAndDoesNotReapplyTemplate(t *testing.T) {
	m, e := testController(t)
	low, high := "02:00:00:00:00:31", "02:00:00:00:00:33"
	_, first := newDeferredAP(t, e, hdapJoinOptions(high, low, "", true))
	m.mu.Lock()
	m.config.Templates = []APTemplate{{ID: "changed", Name: "Changed", ModelID: 123, ApplyOnJoin: true}}
	m.mu.Unlock()
	_, second := newDeferredAP(t, e, hdapJoinOptions(low, high, "", true))
	if first.EntryID != 1 || second.EntryID != 0 || second.HDAPPeerID == nil || *second.HDAPPeerID != 1 {
		t.Fatal("peer Join reallocated IDs", first, second)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.config.APProfiles) != 2 {
		t.Fatal("peer Join created extra profiles")
	}
	for _, p := range m.config.APProfiles {
		if p.InitialTemplate != "" || !strings.HasPrefix(p.Name, "HDAPTest-0000_0") {
			t.Fatal("peer Join reapplied the later template", p)
		}
	}
}

func TestHDAPExistingDeclarationRequiresPeerAndModelFalseDoesNotCreatePair(t *testing.T) {
	m, e := testController(t)
	low, high := "02:00:00:00:00:41", "02:00:00:00:00:43"
	_, ap := newDeferredAP(t, e, hdapJoinOptions(low, high, "", false))
	if len(m.identities) != 1 || ap.HDAPPeerID != nil {
		t.Fatal("HDAP-looking name or declaration created a pair without model flag")
	}
	entry := &cweng.APEntry{MAC: low, HDAPPairReported: true, HDAPPeerMAC: high, HDAPDirection: 1, ConnectionTime: time.Now()}
	initialized := false
	err := m.UpsertPreparedAP(entry, func() error { return nil }, func(*cweng.APEntry, bool) error { initialized = true; return nil })
	if err == nil || initialized {
		t.Fatal("existing Join with missing peer reached initialization", err)
	}
}

func TestHDAPMeshLocalCloseDeletesAssociatedIdentityAndLeavesCAPRunning(t *testing.T) {
	m, e := testController(t, func(e *cweng.Engine) { e.MeshChildJoin = func([6]byte, [6]byte) bool { return true } })
	f, cap := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, cap)
	low, high := "02:00:00:00:00:51", "02:00:00:00:00:53"
	wire, child := newDeferredAP(t, e, hdapJoinOptions(low, high, cap.ID, true))
	if child.HDAPPeerID == nil {
		t.Fatal("HDAP child was not paired")
	}
	m.inventoryMu.Lock()
	oldIdentities := cloneMap(m.identities)
	m.inventoryMu.Unlock()
	m.mu.Lock()
	oldKnown := cloneMap(m.known)
	m.mu.Unlock()
	off := false
	w := callManagement(t, m, "POST", "aps/"+cap.ID+"/settings", APProfile{Options: APOptions{Mesh: &off}})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	waitMeshDeleteReset(t, wire)
	m.inventoryMu.Lock()
	_, lowIdentity := m.identities[low]
	_, highIdentity := m.identities[high]
	m.inventoryMu.Unlock()
	m.mu.Lock()
	_, lowKnown := m.known[low]
	_, highKnown := m.known[high]
	m.mu.Unlock()
	if lowIdentity || highIdentity || lowKnown || highKnown {
		t.Fatal("local Mesh close retained an associated HDAP identity")
	}
	for _, ap := range m.APs() {
		if ap.ID == cap.ID && !ap.ConfigurationActive() {
			t.Fatal("child pair deletion reset the CAP")
		}
	}
	e.Close()
	// Reintroduce component images from before deletion, leaving the durable
	// removal journal intact. Snapshot restoration must not revive either peer.
	if err := atomicJSON(m.inventoryPath(), oldIdentities); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(filepath.Join(filepath.Dir(m.path), "known-aps.json"), oldKnown); err != nil {
		t.Fatal(err)
	}
	restored, _ := meshRestoreManager(t, filepath.Dir(m.path))
	if _, exists := restored.known[low]; exists {
		t.Fatal("old low-MAC identity snapshot bypassed deletion recovery")
	}
	if _, exists := restored.known[high]; exists {
		t.Fatal("old upper-MAC identity snapshot bypassed deletion recovery")
	}
}

func TestHDAPPairCommitFailureSkipsCallbacksAndInterruptedKnownWriteRecovers(t *testing.T) {
	for _, failIdentity := range []bool{true, false} {
		t.Run(map[bool]string{true: "identity_write", false: "known_write"}[failIdentity], func(t *testing.T) {
			m, _ := meshRestoreManager(t, t.TempDir())
			path := filepath.Join(filepath.Dir(m.path), "known-aps.json")
			if failIdentity {
				path = m.inventoryPath()
			}
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			ap := &cweng.APEntry{MAC: "02:00:00:00:00:61", Model: "HDAPTest", ModelID: 123, HDAPPairReported: true, HDAPPeerMAC: "02:00:00:00:00:63", HDAPDirection: 1, HDAPModel: true, ConnectionTime: time.Now()}
			callbacks := 0
			err := m.UpsertPreparedAP(ap, func() error { return nil }, func(*cweng.APEntry, bool) error { callbacks++; return nil })
			if err == nil || callbacks != 0 {
				t.Fatal("failed pair commit ran creation callbacks", err, callbacks)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			restored, _ := meshRestoreManager(t, filepath.Dir(m.path))
			want := 2
			if failIdentity {
				want = 0
			}
			if len(restored.identities) != want || len(restored.known) != want {
				t.Fatal("partial pair commit created one half or lost the committed pair", len(restored.identities), len(restored.known), want)
			}
		})
	}
}

func TestPrivateHDAPPairKeepsAuthenticatedCAPAndEncapsulatedRoleForOfflinePeer(t *testing.T) {
	m, e := testController(t, func(e *cweng.Engine) { e.MeshChildJoin = func([6]byte, [6]byte) bool { return true } })
	f, parent := newMeshDeferredAP(t, e)
	initializeMeshDispatchAP(t, m, e, f, parent)
	low, high := "02:00:00:00:00:71", "02:00:00:00:00:73"
	m.mu.Lock()
	m.config.Mesh.Members = append(m.config.Mesh.Members, MeshMemberPolicy{Parent: parent.ID, MAC: high, Allowed: true})
	m.mu.Unlock()
	b, err := os.ReadFile("../testdata/cw_join_req_0074f150.bin")
	if err != nil {
		t.Fatal(err)
	}
	join, err := capwap.ParsePacket(b)
	if err != nil {
		t.Fatal(err)
	}
	hdapJoinOptions(high, low, parent.ID, true)(join)
	for i, el := range join.Elements {
		if el.Type == 0x25 && len(el.Value) >= 26 && binary.BigEndian.Uint16(el.Value[6:]) == 0x51 {
			info := append([]byte{}, el.Value[10:]...)
			info[15]++
			info = append(info, 13, 1, 1)
			join.Elements[i] = privateSetting(0x51, info)
		}
	}
	value, err := capwap.AssembleMeshPublic([]string{high}, join.Elements)
	if err != nil {
		t.Fatal(err)
	}
	mac, _ := net.ParseMAC(high)
	req, _ := capwap.NewParsedPacket(9)
	req.Control.SeqNum = 31
	req.Elements = []capwap.Element{meshSetting(capwap.VendorRecord{Type: 4, Value: append(mac, value[10:]...)})}
	if _, err := f.conn.Write(req.Assemble()); err != nil {
		t.Fatal(err)
	}
	select {
	case rsp := <-f.responses:
		if rsp.Control.MsgType != 10 || rsp.Control.SeqNum != 31 {
			t.Fatal("wrong parent event response", rsp)
		}
	case <-time.After(time.Second):
		t.Fatal("private HDAP Join was not acknowledged")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range []string{low, high} {
		ap := m.known[id]
		if !ap.Encapsulated || ap.MeshParent != parent.ID || roamingRole(ap) != 5 || ap.HDAPPeerID == nil {
			t.Fatal("paired peer lost its authenticated CAP or changed native role", id, ap)
		}
	}
	if m.known[low].Online || !m.known[high].Online {
		t.Fatal("offline peer got a synthetic RUN transport or physical child did not enter RUN")
	}
}

func TestHDAPDiscoveryDoesNotInventPeerAndExistingPairRemainsDiscoverable(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	low, high := "02:00:00:00:00:81", "02:00:00:00:00:83"
	discovery := cweng.APStatus{ID: low, MAC: low, ModelID: 123, MeshDevice: true, ProductType: 1, HDAPModel: true}
	if err := m.registerDiscoveryAP(discovery); err == nil || len(m.identities) != 0 {
		t.Fatal("Discovery manufactured an HDAP peer", err)
	}
	ap := &cweng.APEntry{MAC: low, Model: "HDAPTest", ModelID: 123, MeshDevice: true, ProductType: 1, HDAPPairReported: true, HDAPPeerMAC: high, HDAPDirection: 1, HDAPModel: true, ConnectionTime: time.Now()}
	if err := m.UpsertPreparedAP(ap, func() error { return nil }, func(ap *cweng.APEntry, first bool) error { return m.registerAPJoin(ap.OfflineStatus(), first) }); err != nil {
		t.Fatal(err)
	}
	if err := m.registerDiscoveryAP(discovery); err != nil || len(m.identities) != 2 || m.known[low].HDAPPeerID == nil {
		t.Fatal("existing paired identity was rejected or recreated by Discovery", err)
	}
}
