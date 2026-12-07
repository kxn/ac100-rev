package cweng

import (
	"context"
	"net"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestDeletedAPKeepsAcceptedFIFOAndResetButRejectsNewWorkAndReports(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:17"
	ap := s.statusLocked()
	e.rememberMeshAP(ap, false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	first, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	var p *capwap.ParsedPacket
	select {
	case p = <-sent:
	case <-ctx.Done():
		t.Fatal("first command missing")
	}
	second, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !e.BeginAPDatabaseDelete(ap) || !e.ForgetAPDatabase(ap) {
		t.Fatal("database deletion rejected current connection")
	}
	if _, err := e.QueueAP(ctx, ap, 7, nil); err == nil {
		t.Fatal("deleted AP accepted new application work")
	}
	if len(e.APs()) != 0 || e.findAP(ap.ID) != nil {
		t.Fatal("deleted DB entry remained visible as a live AP")
	}
	reports := 0
	e.Register(9, 1, "removed-report", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { reports++; return true })
	report, _ := capwap.NewParsedPacket(9)
	report.Control.SeqNum = 7
	e.handleSessionPacket(s, report, report.Assemble())
	if reports != 0 {
		t.Fatal("removed transport dispatched a new application report")
	}
	ack := func(packet *capwap.ParsedPacket) {
		rsp, _ := capwap.NewParsedPacket(packet.Control.MsgType + 1)
		rsp.Control.SeqNum = packet.Control.SeqNum
		rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
		e.handleSessionPacket(s, rsp, rsp.Assemble())
	}
	ack(p)
	if _, err := first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case p = <-sent:
	case <-ctx.Done():
		t.Fatal("accepted FIFO tail lost on DB deletion")
	}
	ack(p)
	if _, err := second.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	reset, err := e.QueueAP(ctx, ap, 17, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case p = <-sent:
	case <-ctx.Done():
		t.Fatal("final Reset missing")
	}
	if p.Control.MsgType != 17 {
		t.Fatal(p.Control.MsgType)
	}
	ack(p)
	if _, err := reset.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDeletedAPCutoffRejectsLateDatabaseUpdatesButAllowsNewConnection(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:17"
	ap := s.statusLocked()
	e.rememberMeshAP(ap, false)
	e.ForgetAPDatabase(ap)
	e.rememberMeshAP(ap, true)
	if len(e.meshInventory()) != 0 {
		t.Fatal("late state recreated removed mesh entry")
	}
	newer := ap
	newer.liveSession = nil
	newer.ConnectedAt = ap.ConnectedAt.Add(time.Second)
	e.rememberMeshAP(newer, false)
	if len(e.meshInventory()) != 1 || e.ForgetAPDatabase(ap) {
		t.Fatal("old deletion removed replacement connection")
	}
}

func TestOfflineDeletedRouterResetUsesCAPAndAcceptsACKAfterAuthorizationRemoval(t *testing.T) {
	e, parent, sent := requestTestSession(t)
	parent.apEntry.MAC = "02:00:00:00:00:11"
	parent.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	parent.multiLinkSet, parent.multiLink = true, 1
	e.RegisterMeshControl(nil, func(string, time.Time, string, uint8) bool { return false })
	e.SetResourceLimits(2, 128)
	id := "02:00:00:00:00:17"
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueDeletedMeshReset(ctx, parent.statusLocked(), id, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-sent:
	case <-ctx.Done():
		t.Fatal("offline role5 Reset never reached CAP")
	}
	b, ok := firstPrivateElement(packet, 0x75)
	macs, _, err := capwap.ParseMeshPublic(b)
	if !ok || err != nil || len(macs) != 1 || macs[0] != id || packet.Control.MsgType != 17 {
		t.Fatal("wrong forwarded Reset identity", packet, err)
	}
	other := newSession(&net.UDPAddr{Port: 12001}, e.acData)
	if !e.registerSession(other) {
		t.Fatal("command-only deleted sidecar consumed an AP admission slot")
	}
	rsp, _ := capwap.NewParsedPacket(18)
	rsp.Control.SeqNum = packet.Control.SeqNum
	rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	e.handlePlainDatagram(wrapMeshTest(t, id, rsp), parent.Addr)
	if _, err := ticket.Wait(ctx); err != nil {
		t.Fatal("already submitted Reset ACK was rejected by revoked membership", err)
	}
	parent.mu.Lock()
	dead, state := parent.dead, parent.State
	parent.mu.Unlock()
	if dead || state != StateRun || e.findAP(id) != nil {
		t.Fatal("child-only Reset reset the CAP or recreated its DB entry", dead, state)
	}
}

func TestDeletedMeshResetCannotBlockFreshPublicOrPrivateJoin(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "public75", true: "private76"}[private], func(t *testing.T) {
			e, parent, sent := requestTestSession(t)
			parent.apEntry.MAC = "02:00:00:00:00:11"
			parent.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
			parent.multiLinkSet, parent.multiLink = true, 1
			id := "02:00:00:00:00:17"
			e.RegisterMeshControl(nil, func(_ string, _ time.Time, child string, _ uint8) bool { return child == id })
			inventory := &joinTestStore{}
			e.UseStore(inventory)
			e.Register(3, 1, "fresh-child-model", func(ctx *Ctx, _, rsp *capwap.ParsedPacket) bool {
				ctx.Session.apEntry.Capabilities = []RadioCapability{{RadioID: 1, MaxPower: 24}}
				setStationResult(rsp, 0)
				return true
			})
			e.RegisterObservationHandlers()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			epoch := time.Now().Add(-time.Hour)
			e.ForgetAPDatabase(APStatus{ID: id, ConnectedAt: epoch})
			ticket, err := e.QueueDeletedMeshReset(ctx, parent.statusLocked(), id, epoch)
			if err != nil {
				t.Fatal(err)
			}
			var reset *capwap.ParsedPacket
			select {
			case reset = <-sent:
			case <-ctx.Done():
				t.Fatal("old Reset was not sent")
			}
			e.mu.Lock()
			old := e.sessions[parent.sessionKey()+"/mesh/"+id]
			e.mu.Unlock()
			if private {
				req, _ := capwap.NewParsedPacket(9)
				req.Control.SeqNum = 31
				req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 4, Value: privateChildJoinForTest(t, id, nil)}})}
				e.handlePlainDatagram(req.Assemble(), parent.Addr)
			} else {
				b, err := os.ReadFile("../testdata/cw_join_req_0074f150.bin")
				if err != nil {
					t.Fatal(err)
				}
				req, err := capwap.ParsePacket(b)
				if err != nil {
					t.Fatal(err)
				}
				req.Control.SeqNum = 31
				mac, _ := net.ParseMAC(id)
				req.Elements = append(req.Elements, capwap.Element{Type: 0x26, Value: append([]byte{0, 0, 0, 0, 0, 4, 0, 6}, mac...)})
				e.handlePlainDatagram(wrapMeshTest(t, id, req), parent.Addr)
			}
			select {
			case <-sent:
			case <-ctx.Done():
				t.Fatal("fresh child Join was blocked by old Reset transport")
			}
			child := e.findAP(id)
			if child == nil || !child.Created.After(epoch) || inventory.calls != 1 {
				t.Fatal("fresh Join did not create a new AP entry", inventory.calls)
			}
			if _, err := ticket.Wait(ctx); err == nil {
				t.Fatal("unacknowledged old Reset was reported successful")
			}
			late, _ := capwap.NewParsedPacket(18)
			late.Control.SeqNum = reset.Control.SeqNum
			setStationResult(late, 0)
			e.handlePlainDatagram(wrapMeshTest(t, id, late), parent.Addr)
			// Delayed removal of the old command transport must not erase
			// the replacement at the same key, regardless of scheduling.
			e.removeSession(old)
			e.mu.Lock()
			current := e.sessions[child.sessionKey()]
			e.mu.Unlock()
			parent.mu.Lock()
			parentDead := parent.dead
			parent.mu.Unlock()
			child.mu.Lock()
			childDead := child.dead
			child.mu.Unlock()
			if current != child || parentDead || childDead || child.databaseDeleted.Load() {
				t.Fatal("old Reset completion or late ACK removed the new child or CAP")
			}
		})
	}
}

func TestDeletedMeshResetQueueFailurePreservesPreviouslyAcceptedCommands(t *testing.T) {
	e, parent, sent := requestTestSession(t)
	parent.apEntry.MAC = "02:00:00:00:00:11"
	parent.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	parent.multiLinkSet, parent.multiLink = true, 1
	e.RegisterMeshControl(nil, func(string, time.Time, string, uint8) bool { return false })
	e.SetResourceLimits(2, 1)
	child := meshTransportChildForTest(e, parent)
	child.onTeardown, child.onDelete = e.removeSession, e.removeSession
	if !e.registerSession(child) {
		t.Fatal("child fixture rejected")
	}
	ap := child.statusLocked()
	e.rememberMeshAP(ap, false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	first, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-sent:
	case <-ctx.Done():
		t.Fatal("first command missing")
	}
	second, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.BeginAPDatabaseDelete(ap)
	e.ForgetAPDatabase(ap)
	if ticket, err := e.QueueDeletedMeshReset(ctx, parent.statusLocked(), ap.ID, ap.ConnectedAt); err == nil || ticket != nil {
		t.Fatal("Reset was not rejected by the full queue", err)
	}
	ack := func(p *capwap.ParsedPacket) {
		rsp, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
		rsp.Control.SeqNum = p.Control.SeqNum
		setStationResult(rsp, 0)
		e.handlePlainDatagram(wrapMeshTest(t, ap.ID, rsp), parent.Addr)
	}
	ack(packet)
	if _, err := first.Wait(ctx); err != nil {
		t.Fatal("rejected Reset canceled the already active transaction", err)
	}
	select {
	case packet = <-sent:
	case <-ctx.Done():
		t.Fatal("rejected Reset erased the accepted FIFO tail")
	}
	ack(packet)
	if _, err := second.Wait(ctx); err != nil {
		t.Fatal("accepted FIFO tail failed after Reset submission failure", err)
	}
	child.mu.Lock()
	dead := child.dead
	child.mu.Unlock()
	if dead || e.findAP(ap.ID) != nil {
		t.Fatal("failed Reset destroyed the retained transport or resurrected AP inventory")
	}
}
