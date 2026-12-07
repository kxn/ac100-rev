package cweng

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
)

func privateChildJoinForTest(t *testing.T, id string, checksum []byte) []byte {
	t.Helper()
	b, err := os.ReadFile("../testdata/cw_join_req_0074f150.bin")
	if err != nil {
		t.Fatal(err)
	}
	p, err := capwap.ParsePacket(b)
	if err != nil {
		t.Fatal(err)
	}
	mac, _ := net.ParseMAC(id)
	board := append([]byte{0, 0, 0, 0, 0, 4, 0, 6}, mac...)
	p.Elements = append(p.Elements, capwap.Element{Type: 0x26, Value: board})
	if checksum != nil {
		p.Elements = append(p.Elements, vendorElement(0x41, checksum))
	}
	// Same MAC6 + ordinary TLVs layout as sub4/5, excluding the outer
	// count/MAC-list/length of public75.
	public, err := capwap.AssembleMeshPublic([]string{id}, p.Elements)
	if err != nil {
		t.Fatal(err)
	}
	return append(append([]byte{}, mac...), public[10:]...)
}

func TestMeshPrivateJoinEntersRunAndReturnsInheritedChecksum(t *testing.T) {
	for _, tc := range []struct {
		name     string
		master   bool
		checksum []byte
		code     uint32
	}{
		{"master-matched", true, make([]byte, 16), 3},
		{"master-changed", true, bytes.Repeat([]byte{1}, 16), 4},
		{"standby", false, make([]byte, 16), 2},
		{"no-checksum", true, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, parent, sent := requestTestSession(t)
			parent.apEntry.MAC = "02:00:00:00:00:01"
			parent.apEntry.GeneralCapabilities = []uint32{0, 1 << 12}
			parent.multiLinkSet = true
			if tc.master {
				parent.multiLink = 1
			}
			e.observeSessionState(parent.statusLocked())
			childID := "02:00:00:00:00:09"
			e.RegisterMeshControl(nil, func(p string, _ time.Time, child string, kind uint8) bool {
				return p == parent.apEntry.MAC && child == childID && kind == 1
			})
			joins, runs, masters := 0, 0, 0
			teardowns := 0
			e.RegisterEnt(0, 100, "observe-private-sidecar", func(_ *Ctx, _, _ *capwap.ParsedPacket) bool { teardowns++; return true })
			e.OnAPJoin = func(ap APStatus, first bool) error {
				if ap.ID != childID || !ap.Encapsulated || !first {
					t.Error("wrong child registration", ap.ID, first)
				}
				joins++
				return nil
			}
			e.OnEntRun = func(*Session) error { runs++; return nil }
			e.OnMaster = func(ap APStatus) {
				if ap.ID == childID {
					masters++
				}
			}
			e.Register(3, 1, "child-router-model", func(ctx *Ctx, _, _ *capwap.ParsedPacket) bool {
				ctx.Session.apEntry.ProductType = 1
				ctx.Session.apEntry.GeneralCapabilities = []uint32{0, 1 << 19}
				ctx.Session.apEntry.Capabilities = []RadioCapability{{RadioID: 1, MaxPower: 24}}
				return true
			})
			req, _ := capwap.NewParsedPacket(9)
			req.Control.SeqNum = 21
			req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 4, Value: privateChildJoinForTest(t, childID, tc.checksum)}})}
			e.handleSessionPacket(parent, req, req.Assemble())
			rsp := <-sent
			b, ok := firstPrivateElement(rsp, 0x76)
			rows, err := capwap.ParseVendorList(b)
			if !ok || err != nil || len(rows) != 1 || rows[0].Type != 5 || meshMAC(rows[0].Value[:6]) != childID {
				t.Fatal("missing private76/sub5 child result", rows, err)
			}
			els, err := capwap.ParseElements(rows[0].Value, 6, len(rows[0].Value)-6)
			inner := &capwap.ParsedPacket{Elements: els}
			if err != nil || !successfulResponse(inner) {
				t.Fatal("child Join rejected", els, err)
			}
			b, haveCode := firstPrivateElement(inner, 0x40)
			if haveCode != (tc.checksum != nil) || haveCode && binary.BigEndian.Uint32(b) != tc.code {
				t.Fatal("wrong inherited master/checksum reply", b)
			}
			child := e.findAP(childID)
			if child == nil || child.State != StateRun || child.statusLocked().ConfigurationActive() != tc.master || joins != 1 || runs != 1 || masters != btoi(tc.master) {
				t.Fatal("private Join did not enter the correct logical RUN state", joins, runs, masters, child)
			}
			if len(child.timers) != 0 || parent.State != StateRun || parent.LastReqSeq != 21 {
				t.Fatal("child inherited an independent timer or changed CAP state")
			}
			// The cached parent response handles duplicate requests without
			// registering or firing RUN/master callbacks a second time.
			e.handleSessionPacket(parent, req, req.Assemble())
			duplicate := <-sent
			if !bytes.Equal(rsp.Assemble(), duplicate.Assemble()) || joins != 1 || runs != 1 {
				t.Fatal("duplicate parent event repeated child Join")
			}
			// Sub7 op1 removes that CAP's existing child and its live epoch.
			mac, _ := net.ParseMAC(childID)
			node := append(append([]byte{}, mac...), make([]byte, 32)...)
			req.Control.SeqNum++
			req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 7, Value: append([]byte{1, 0, 1}, node...)}})}
			e.handleSessionPacket(parent, req, req.Assemble())
			<-sent
			if e.findAP(childID) != nil || !child.dead || parent.dead || teardowns != 0 {
				t.Fatal("child leave failed, tore down CAP or emitted a nonexistent transport ent0", teardowns)
			}
		})
	}
}

func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestMeshPrivateJoinRejectsUnapprovedAndMalformedChildren(t *testing.T) {
	e, parent, sent := requestTestSession(t)
	parent.apEntry.MAC = "02:00:00:00:00:01"
	parent.apEntry.GeneralCapabilities = []uint32{0, 1 << 12}
	childID := "02:00:00:00:00:09"
	e.RegisterMeshControl(nil, func(string, time.Time, string, uint8) bool { return false })
	req, _ := capwap.NewParsedPacket(9)
	req.Control.SeqNum = 1
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 4, Value: privateChildJoinForTest(t, childID, nil)}})}
	e.handleSessionPacket(parent, req, req.Assemble())
	rsp := <-sent
	b, _ := firstPrivateElement(rsp, 0x76)
	rows, err := capwap.ParseVendorList(b)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	els, err := capwap.ParseElements(rows[0].Value, 6, len(rows[0].Value)-6)
	if err != nil || successfulResponse(&capwap.ParsedPacket{Elements: els}) || e.findAP(childID) != nil {
		t.Fatal("unapproved child was admitted", els, err)
	}
	for _, value := range [][]byte{{1, 2}, {2, 0, 0, 0, 0, 9, 0, 0x26, 0xff, 0xff}} {
		req.Control.SeqNum++
		req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 4, Value: value}})}
		e.handleSessionPacket(parent, req, req.Assemble())
		<-sent
		if e.findAP(childID) != nil || parent.dead {
			t.Fatal("malformed child changed sessions")
		}
	}
}
