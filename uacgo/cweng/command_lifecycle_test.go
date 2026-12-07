package cweng

import (
	"context"
	"testing"
	"time"
	"uacgo/capwap"
)

func ackQueued(t *testing.T, e *Engine, s *Session, p *capwap.ParsedPacket) {
	t.Helper()
	ack, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
	ack.Control.SeqNum = p.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	e.handleSessionPacket(s, ack, ack.Assemble())
}

func TestAcceptedCommandSurvivesCallerDeadlineAndRetainsFIFO(t *testing.T) {
	e, s, sent := requestTestSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	first, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	second, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err = first.Wait(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	ackQueued(t, e, s, p)
	wait, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err = first.Wait(wait); err != nil {
		t.Fatal("caller cancellation discarded accepted command", err)
	}
	select {
	case p = <-sent:
	case <-wait.Done():
		t.Fatal("accepted FIFO entry was canceled by waiter")
	}
	ackQueued(t, e, s, p)
	if _, err = second.Wait(wait); err != nil {
		t.Fatal(err)
	}
}

func TestImageTransferGatesConfigurationAndResetACKClosesSuccessfully(t *testing.T) {
	e, s, sent := requestTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	image, err := e.QueueAP(ctx, s.statusLocked(), 15, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	ackQueued(t, e, s, p)
	if _, err = image.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	config, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = config.Wait(ctx); err == nil {
		t.Fatal("configuration bypassed image-transfer FSM gate")
	}
	select {
	case <-sent:
		t.Fatal("blocked configuration transmitted")
	default:
	}
	reset, err := e.QueueAP(ctx, s.statusLocked(), 17, nil)
	if err != nil {
		t.Fatal(err)
	}
	p = <-sent
	s.mu.Lock()
	state := s.State
	s.mu.Unlock()
	if state != StateReset {
		t.Fatalf("Reset did not enter RESET: %d", state)
	}
	ackQueued(t, e, s, p)
	if _, err = reset.Wait(ctx); err != nil {
		t.Fatal("Reset ACK raced session closure", err)
	}
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	if !dead {
		t.Fatal("Reset ACK retained session")
	}
}

func TestOneWayResetDeletesSessionAfterSend(t *testing.T) {
	e, s, sent := requestTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueSendAP(ctx, s.statusLocked(), 17, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	<-sent
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	if !dead {
		t.Fatal("one-way Reset awaited an ACK")
	}
}
