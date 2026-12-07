package cweng

import (
	"context"
	"testing"
	"time"
)

func TestCommandQueueUsesV4RetransmitParameters(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.mu.Lock()
	s.apEntry.GeneralCapabilities[0] |= 1 << 11
	s.RetransInterval = 20
	s.RetransMax = 1
	ap := s.statusLocked()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-sent:
		case <-ctx.Done():
			t.Fatalf("retransmit %d did not transmit", i)
		}
	}
	select {
	case <-sent:
		t.Fatal("command exceeded RetransMax")
	case <-time.After(120 * time.Millisecond):
	}
	if _, err := cmd.Wait(ctx); err == nil {
		t.Fatal("unacknowledged command reported success")
	}
	s.mu.Lock()
	dead := s.dead
	s.mu.Unlock()
	if !dead {
		t.Fatal("retransmit exhaustion did not tear the session down")
	}
}
