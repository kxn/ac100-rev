package cweng

import (
	"context"
	"encoding/binary"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestMeshDiscoveryMixedReportTakesDiscoveryBranchBeforeReoperation(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.MeshDevice = true
	s.apEntry.MAC = "02:00:00:00:00:01"
	s.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	e.MeshSettings = func(APStatus) (bool, bool) { return true, true }
	scanning := true
	e.MeshDiscoveryActive = func(string) bool { return scanning }
	calls := 0
	e.OnMeshDiscovery = func(ap APStatus, rows []MeshDiscovery, ops []MeshOperationStatus) {
		if ap.ID != s.apEntry.MAC || len(rows) != 2 || len(ops) != 1 || rows[0].MAC != rows[1].MAC || rows[1].UplinkType != 1 {
			t.Fatal("mixed/duplicate-path callback fields", ap, rows, ops)
		}
		calls++
	}
	e.RegisterMeshControl(nil, nil)
	discovery := []byte{0, 2}
	for _, uplink := range []byte{2, 1} {
		row := make([]byte, 81)
		copy(row, []byte{2, 0, 0, 0, 0, 1})
		row[6], row[7] = uplink, 196
		copy(row[8:], []byte{2, 0, 0, 0, 0, 2})
		discovery = append(discovery, row...)
	}
	status := []byte{0, 1, 2, 0, 0, 0, 0, 2, 1, 0, 0, 0, 0, 0, 1}
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 1, Value: discovery}, {Type: 0x16, Value: status}})}
	rsp, _ := capwap.NewParsedPacket(10)
	s.mu.Lock()
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	s.mu.Unlock()
	if calls != 1 {
		t.Fatal("discovery callback not reached")
	}
	select {
	case packet := <-sent:
		t.Fatal("scanning mixed report prematurely paired a candidate", packet)
	case <-time.After(20 * time.Millisecond):
	}
	scanning = false
	s.mu.Lock()
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	s.mu.Unlock()
	select {
	case packet := <-sent:
		rows, err := capwap.ParseVendorList(packet.Elements[0].Value[10:])
		if err != nil || len(rows) != 1 || rows[0].Type != 2 || binary.BigEndian.Uint16(rows[0].Value) != 1 {
			t.Fatal("non-scan report lost ordinary reoperation", rows, err)
		}
		ackQueued(t, e, s, packet)
	case <-time.After(time.Second):
		t.Fatal("ordinary reoperation was permanently suppressed")
	}
}

func TestMeshReoperationUses13ByteWireRowsAndOriginalBranches(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	e.MeshSettings = func(APStatus) (bool, bool) { return true, true }
	e.RegisterMeshControl(nil, nil)
	// product1/state1: pair; product0/policy0/state3: unpair;
	// product2/policy1: never eligible; already enabled: no second pair.
	// Use explicitly laid out wire records to avoid sharing a Go encoder.
	value := []byte{0, 4,
		2, 0, 0, 0, 0, 1, 1, 0, 0, 0, 0, 0, 1,
		2, 0, 0, 0, 0, 2, 0, 1, 0, 0, 0, 0, 3,
		2, 0, 0, 0, 0, 3, 2, 0, 0, 0, 0, 1, 1,
		2, 0, 0, 0, 0, 4, 1, 1, 0, 0, 0, 0, 1}
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x16, Value: value}})}
	s.mu.Lock()
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, nil)
	s.mu.Unlock()
	for i, typ := range []uint16{2, 9} {
		select {
		case p := <-sent:
			rows, err := capwap.ParseVendorList(p.Elements[0].Value[10:])
			if err != nil || len(rows) != 1 || rows[0].Type != typ || len(rows[0].Value) != 8 || rows[0].Value[7] != byte(i+1) {
				t.Fatalf("wrong reoperation %d: %+v %v", i, rows, err)
			}
			ack, _ := capwap.NewParsedPacket(8)
			ack.Control.SeqNum = p.Control.SeqNum
			ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
			e.handleSessionPacket(s, ack, ack.Assemble())
		case <-time.After(time.Second):
			t.Fatal("missing Mesh reoperation")
		}
	}
	// A following command proves both ACK barriers have drained.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueSendAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	p := <-sent
	if len(p.Elements) != 0 {
		t.Fatal("unexpected additional reoperation")
	}
}
