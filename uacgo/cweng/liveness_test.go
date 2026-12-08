package cweng

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
)

func TestEchoIntervalEventMatchesOriginalWithoutRefreshingWatchdog(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-management-master-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Timers []struct {
			Version     string
			Interval    int
			MissLimit   int `json:"miss_limit"`
			MissedAfter int `json:"missed_after"`
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Timers) != 6 {
		t.Fatal("missing V4/V6 event evidence", err)
	}
	for _, row := range evidence.Timers {
		t.Run(row.Version+"/"+time.Duration(row.Interval).String(), func(t *testing.T) {
			e := &Engine{}
			s := newSession(&net.UDPAddr{}, &AcDataCounters{})
			s.State, s.EchoInterval, s.EchoWatchdog = StateRun, 300, 4
			s.setTimer(TimerEchoInterval)
			defer s.clearTimers()
			generation, timer := s.timerGeneration, s.timers[TimerEchoInterval]
			ap := APStatus{ConnectedAt: s.Created, liveSession: s}
			ticket, err := e.QueueEchoInterval(context.Background(), ap, uint8(row.Interval))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err = ticket.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.EchoInterval != row.Interval || s.EchoWatchdog != uint32(row.MissedAfter) || s.EchoMaxMisses != row.MissLimit || s.timerGeneration != generation || s.timers[TimerEchoInterval] != timer {
				t.Fatal("event refreshed watchdog or changed pending timer", s.EchoInterval, s.EchoWatchdog, s.EchoMaxMisses, s.timerGeneration)
			}
		})
	}
}

func TestEchoIntervalEventsKeepFIFOAndDoNotHideDeadAPAcrossMasterReplays(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.mu.Lock()
	s.EchoInterval, s.EchoWatchdog = 300, 4
	s.setTimer(TimerEchoInterval)
	gen, timer := s.timerGeneration, s.timers[TimerEchoInterval]
	ap := s.statusLocked()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Keep an ordinary configuration request waiting for its actual ACK.
	packet, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-sent
	var updates []*CommandTicket
	var applied []int
	s.mu.Lock() // Queueing is safe even inside a session callback.
	for i := 0; i < 128; i++ {
		ticket, err := e.QueueEchoInterval(ctx, ap, uint8(10+i%100))
		if err != nil {
			s.mu.Unlock()
			t.Fatal(err)
		}
		ticket.OnComplete(func(_ CommandResult, _ error) {
			s.mu.Lock()
			applied = append(applied, s.EchoInterval)
			s.mu.Unlock()
		})
		updates = append(updates, ticket)
	}
	s.mu.Unlock()
	for _, ticket := range updates {
		if _, err = ticket.Wait(ctx); err != nil {
			t.Fatal("timer event waited for packet ACK", err)
		}
	}
	for i, interval := range applied {
		if interval != 10+i%100 {
			t.Fatal("independent manager events reordered or collapsed", i, interval)
		}
	}
	if len(applied) != 128 {
		t.Fatal("manager event lost its completion", len(applied))
	}
	s.mu.Lock()
	if s.EchoInterval != 37 || s.EchoWatchdog != 4 || s.timers[TimerEchoInterval] != timer || s.timerGeneration != gen {
		s.mu.Unlock()
		t.Fatal("master replay postponed watchdog expiry")
	}
	s.mu.Unlock()
	// The already armed timeout remains valid and counts the fifth miss.
	s.expireFSMTimer(TimerEchoInterval, gen)
	s.mu.Lock()
	next := s.timerGeneration
	missed := s.EchoWatchdog
	s.mu.Unlock()
	if missed != 5 {
		t.Fatal("pending timeout was invalidated", missed)
	}
	s.expireFSMTimer(TimerEchoInterval, next)
	if _, err = packet.Wait(ctx); err == nil {
		t.Fatal("dead AP's held packet succeeded")
	}
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	if !dead {
		t.Fatal("repeated master events kept silent AP online")
	}
}

func TestEchoIntervalEventCannotUpdateReplacementConnection(t *testing.T) {
	e := &Engine{}
	old := newSession(&net.UDPAddr{}, &AcDataCounters{})
	replacement := newSession(&net.UDPAddr{}, &AcDataCounters{})
	old.mu.Lock()
	ticket, err := e.QueueEchoInterval(context.Background(), APStatus{ConnectedAt: old.Created, liveSession: old}, 19)
	if err != nil {
		old.mu.Unlock()
		t.Fatal(err)
	}
	old.closeSession(false)
	old.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err = ticket.Wait(ctx); err == nil {
		t.Fatal("closed epoch accepted timer event")
	}
	if replacement.EchoInterval != 30 {
		t.Fatal("old event changed replacement")
	}
	if _, err = e.QueueEchoInterval(ctx, APStatus{ConnectedAt: old.Created, liveSession: replacement}, 20); err == nil {
		t.Fatal("mismatched snapshot accepted")
	}
}
