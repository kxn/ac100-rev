package cweng

import (
	"net"
	"reflect"
	"testing"
	"uacgo/capwap"
)

func attachedSessionForLifecycle(t *testing.T, e *Engine, port int) *Session {
	t.Helper()
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	for i, name := range []string{"cw_join_req_0074f150.bin", "cw_cfg_req_0074ef5c.bin", "cw_cse_req_0074ee9c.bin"} {
		e.handlePlainDatagram(withSeq(t, name, byte(i+1)), addr)
	}
	s := e.sessionFor(addr)
	if s == nil || s.State != StateRun {
		t.Fatal("fixture did not reach RUN", s)
	}
	return s
}

func TestTeardownEmitsEntZeroAfterRemovalAndReturnsOccupancy(t *testing.T) {
	for _, timer := range []uint32{TimerEchoInterval, TimerRetransmit} {
		e, err := NewEngine(0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		e.sendToForTest = func(*net.UDPAddr, []byte) error { return nil }
		e.RegisterAttachHandlers(fixtureIdentity{})
		e.OnAPState = func(ap APStatus) {
			if !ap.Online && e.sessionFor(ap.liveSession.Addr) != nil {
				t.Error("offline callback ran before session-table removal")
			}
		}
		var got []int
		e.RegisterEnt(0, 80, "first", func(ctx *Ctx, _, _ *capwap.ParsedPacket) bool {
			if e.sessionFor(ctx.Session.Addr) != nil {
				t.Error("ent0 ran before table removal")
			}
			if e.acData.JoinCount.Load() != 1 || e.acData.RunCount.Load() != 1 {
				t.Error("occupancy released before ent0 callbacks")
			}
			got = append(got, 80)
			return false
		})
		e.RegisterEnt(0, 110, "second", func(_ *Ctx, _, _ *capwap.ParsedPacket) bool { got = append(got, 110); return true })
		s := attachedSessionForLifecycle(t, e, 10000+int(timer))
		if e.acData.JoinCount.Load() != 1 || e.acData.RunCount.Load() != 1 {
			t.Fatal("bad occupancy before teardown")
		}
		s.mu.Lock()
		s.EchoMaxMisses = 0
		_ = s.processEvent(&Event{ID: EventTimeout, Timer: timer})
		s.teardown() // repeated close must not notify or decrement again
		s.mu.Unlock()
		if !reflect.DeepEqual(got, []int{110, 80}) || !s.dead || e.acData.JoinCount.Load() != 0 || e.acData.RunCount.Load() != 0 {
			t.Fatal("teardown callback/counter mismatch", got, e.acData.JoinCount.Load(), e.acData.RunCount.Load())
		}
	}
}

func TestTeardownResetDeletionKeepsEntTwoSeparateFromEntZero(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.sendToForTest = func(*net.UDPAddr, []byte) error { return nil }
	e.RegisterAttachHandlers(fixtureIdentity{})
	var got []int
	for _, event := range []uint{0, 2} {
		event := event
		e.RegisterEnt(event, 100, "lifecycle", func(_ *Ctx, _, _ *capwap.ParsedPacket) bool { got = append(got, int(event)); return true })
	}
	s := attachedSessionForLifecycle(t, e, 10020)
	s.mu.Lock()
	_ = s.processEvent(&Event{ID: EventSendPkt, MsgType: 17})
	if e.acData.JoinCount.Load() != 1 || e.acData.RunCount.Load() != 0 {
		t.Error("Reset did not leave RUN exactly once")
	}
	_ = s.recvResult(18, true)
	s.delete()
	s.mu.Unlock()
	if !reflect.DeepEqual(got, []int{2}) || e.acData.JoinCount.Load() != 0 || e.acData.RunCount.Load() != 0 {
		t.Fatal("Reset deletion emitted extra ent0 or retained occupancy", got)
	}
}

func TestTeardownOldConnectionCannotConsumeReplacementOccupancy(t *testing.T) {
	counters := &AcDataCounters{}
	old, current := newSession(&net.UDPAddr{}, counters), newSession(&net.UDPAddr{}, counters)
	for _, s := range []*Session{old, current} {
		for _, event := range []Event{{ID: EventDTLSEstab}, {ID: EventCheckPassed, MsgType: 3}, {ID: EventCheckPassed, MsgType: 5}, {ID: EventCheckPassed, MsgType: 11}} {
			if err := s.processEvent(&event); err != nil {
				t.Fatal(err)
			}
		}
	}
	old.teardown()
	old.teardown()
	old.delete()
	// An uncounted failed Join/logical connection must not subtract another AP.
	uncounted := newSession(&net.UDPAddr{}, counters)
	uncounted.State = StateRun
	uncounted.teardown()
	if counters.JoinCount.Load() != 1 || counters.RunCount.Load() != 1 {
		t.Fatal("old/unowned cleanup changed new occupancy")
	}
	current.teardown()
	if counters.JoinCount.Load() != 0 || counters.RunCount.Load() != 0 {
		t.Fatal("occupancy leaked across reconnect")
	}
}

func TestTeardownDataCheckRecoveryRetainsRunMasterCallbacks(t *testing.T) {
	for _, child := range []bool{false, true} {
		e, err := NewEngine(0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		s := newSession(&net.UDPAddr{}, e.acData)
		s.apEntry = &APEntry{MAC: "02:00:00:00:00:09"}
		if child {
			parent := newSession(&net.UDPAddr{}, e.acData)
			parent.apEntry = &APEntry{MAC: "02:00:00:00:00:01"}
			s.meshParent = parent
			s.apEntry.ProductType = 1
			e.rememberMeshAP(APStatus{ID: parent.apEntry.MAC, Online: true, MultiLinkSet: true, MultiLink: 0}, false)
		}
		s.State = StateDateCheck
		s.onAPState = e.observeSessionState
		masters, runs := 0, 0
		e.OnMaster = func(APStatus) { masters++ }
		s.onEnterRun = func(s *Session) error {
			runs++
			if s.State != StateRun || e.acData.RunCount.Load() != 1 {
				t.Error("DATA_CHECK differs from original state/count-before-ent1 order")
			}
			return nil
		}
		if err := s.recvResult(13, true); err != nil {
			t.Fatal(err)
		}
		if runs != 1 || masters != btoi(!child) || s.statusLocked().ConfigurationActive() == child {
			t.Fatal("recovery skipped master callback or role5 inheritance", child, runs, masters, s.multiLink)
		}
		s.teardown()
	}
}
