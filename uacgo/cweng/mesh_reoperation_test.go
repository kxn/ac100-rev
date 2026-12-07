package cweng

import (
	"context"
	"testing"
	"time"
	"uacgo/capwap"
)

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
