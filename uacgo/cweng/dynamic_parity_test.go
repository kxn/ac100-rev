package cweng

import (
	"context"
	"strconv"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestReauditOneWayRoamingResult(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.RetransMax = 1
	s.RetransInterval = 10
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p := capwap.PrivRoamingCalcResult{APs: [][6]byte{{2, 1}}, Stations: []capwap.RoamResultStation{{MAC: [6]byte{2, 2}}}}
	el := capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x59, []capwap.PrivElementValue{{Type: 0x59, Value: p.AssembleValue()}})}
	ticket, err := e.QueueSendAP(ctx, s.statusLocked(), 7, []capwap.Element{el})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ticket.Wait(ctx)
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	if dead || len(sent) != 1 || err != nil {
		t.Fatalf("original sends0x59 once without ACK; Go sends=%d dead=%v err=%v", len(sent), dead, err)
	}
}

func TestNotificationFIFOAndPinnedSession(t *testing.T) {
	e, s, sent := requestTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.mu.Lock()
	ap := s.statusLocked()
	first, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.QueueSendAP(ctx, ap, 7, []capwap.Element{{Type: 0x17, Value: []byte{1}}})
	if err != nil {
		t.Fatal(err)
	}
	third, err := e.QueueAP(ctx, ap, 7, nil)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	command := <-sent
	select {
	case <-sent:
		t.Fatal("notification bypassed outstanding configuration")
	default:
	}
	ack := func(p *capwap.ParsedPacket) {
		r, _ := capwap.NewParsedPacket(8)
		r.Control.SeqNum = p.Control.SeqNum
		r.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
		s.mu.Lock()
		s.acknowledge(r)
		s.mu.Unlock()
	}
	ack(command)
	if _, err := first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	notification := <-sent
	command = <-sent // no ACK for the notification
	result, err := second.Wait(ctx)
	if err != nil || result.Status != "sent" || result.Sequence != notification.Control.SeqNum {
		t.Fatal(result, err)
	}
	ack(command)
	if _, err := third.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	old := ap
	old.ConnectedAt = old.ConnectedAt.Add(-time.Second)
	if err := e.Send(PinAP(ctx, old), ap.ID, 7, nil); err == nil {
		t.Fatal("old epoch sent to reconnected AP")
	}
	select {
	case <-sent:
		t.Fatal("stale send reached the wire")
	default:
	}
}

func TestNotificationRequestWithoutRetransmitCapability(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.RetransInterval, s.RetransMax = 10, 5
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ticket.Wait(ctx); err == nil {
		t.Fatal("missing ACK reported success")
	}
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	if len(sent) != 1 || !dead {
		t.Fatalf("without capability11: sends=%d dead=%v", len(sent), dead)
	}
}

func TestUnmatchedResponseDoesNotReachStatefulListeners(t *testing.T) {
	e, s, sent := requestTestSession(t)
	calls := 0
	e.Register(8, 1, "stateful", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { calls++; return true })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = p.Control.SeqNum + 1
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	e.handleSessionPacket(s, ack, ack.Assemble())
	if calls != 0 {
		t.Fatal("stale response reached listeners")
	}
	ack.Control.SeqNum = p.Control.SeqNum
	e.handleSessionPacket(s, ack, ack.Assemble())
	if _, err := ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	e.handleSessionPacket(s, ack, ack.Assemble())
	if calls != 1 {
		t.Fatalf("matched response dispatched %d times", calls)
	}
}

func TestJoinRejectionAndChangeStateResultFollowOriginalDispatch(t *testing.T) {
	for _, code := range []uint32{1, 7, 23} {
		t.Run("result-"+strconv.FormatUint(uint64(code), 10), func(t *testing.T) {
			e, s, sent := requestTestSession(t)
			s.State = StateJoinWait
			e.Register(3, 1, "reject-join", func(_ *Ctx, _, rsp *capwap.ParsedPacket) bool {
				setStationResult(rsp, code)
				return true
			})
			req, _ := capwap.NewParsedPacket(3)
			req.Control.SeqNum = 1
			e.handleSessionPacket(s, req, req.Assemble())
			if len(sent) != 0 || s.dead != (code != 7) || code == 7 && s.State != StateJoinWait {
				t.Fatal("denied Join sent a response or used the wrong lifecycle", code, len(sent), s.dead, s.State)
			}
		})
	}
	for _, kind := range []uint32{9, 11} {
		e, s, sent := requestTestSession(t)
		if kind == 11 {
			s.State = StateConfigure
		}
		calls := 0
		e.Register(kind, 1, "stateful-result-listener", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { calls++; return true })
		req, _ := capwap.NewParsedPacket(kind)
		req.Control.SeqNum = 1
		setStationResult(req, 1)
		e.handleSessionPacket(s, req, req.Assemble())
		if kind == 11 {
			if calls != 0 || len(sent) != 0 || !s.dead {
				t.Fatal("failed Change State reached listeners or RUN", calls, len(sent), s.State)
			}
		} else if calls != 1 || len(sent) != 1 || s.dead {
			t.Fatal("unrelated event acquired a Change State result gate")
		}
	}
}
