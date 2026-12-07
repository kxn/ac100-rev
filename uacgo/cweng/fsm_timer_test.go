package cweng

import (
	"net"
	"testing"
)

func TestFSMTransitionsReplaceSingleOriginalTimer(t *testing.T) {
	s := newSession(&net.UDPAddr{}, &AcDataCounters{})
	defer s.clearTimers()
	for _, step := range []struct {
		event Event
		timer uint
	}{
		{Event{ID: EventDTLSSetup}, TimerWaitDTLS},
		{Event{ID: EventDTLSEstab}, TimerWaitJoin},
		{Event{ID: EventCheckPassed, MsgType: MsgJoin}, TimerWaitJoin},
		{Event{ID: EventCheckPassed, MsgType: MsgConfigStatus}, TimerChangeStatePend},
		{Event{ID: EventCheckPassed, MsgType: MsgChangeStateEvent}, TimerEchoInterval},
	} {
		if err := s.processEvent(&step.event); err != nil {
			t.Fatal(err)
		}
		if len(s.timers) != 1 || s.timers[step.timer] == nil {
			t.Fatal("transition retained an earlier FSM timer", step.event, s.timers)
		}
	}
	if s.State != StateRun {
		t.Fatal("not RUN")
	}
}

func TestFSMRearmedAndCancelledTimersRejectAlreadyStartedCallbacks(t *testing.T) {
	s := newSession(&net.UDPAddr{}, &AcDataCounters{})
	s.State = StateRun
	defer s.clearTimers()
	s.setTimer(TimerEchoInterval)
	old := s.timerGeneration
	// Represents a timeout that has started but is waiting on the AP mutex
	// while a just-received Echo restarts the watchdog timer.
	if err := s.recvResult(MsgEcho, true); err != nil {
		t.Fatal(err)
	}
	current := s.timerGeneration
	s.expireFSMTimer(TimerEchoInterval, old)
	if s.EchoWatchdog != 0 || s.timers[TimerEchoInterval] == nil {
		t.Fatal("old callback consumed the new Echo timer")
	}
	s.expireFSMTimer(TimerEchoInterval, current)
	if s.EchoWatchdog != 1 || s.timers[TimerEchoInterval] == nil {
		t.Fatal("current timeout did not advance/rearm watchdog")
	}
	cancelled := s.timerGeneration
	s.clearTimers()
	s.expireFSMTimer(TimerEchoInterval, cancelled)
	if s.EchoWatchdog != 1 || len(s.timers) != 0 || s.dead {
		t.Fatal("cancelled timeout changed the session")
	}
}
