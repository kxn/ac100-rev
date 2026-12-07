package cweng

import (
	"context"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestRequestRetransmitBackoffStopsAtMax(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.GeneralCapabilities = []uint32{1 << 11}
	s.RetransInterval = 20 // milliseconds
	s.RetransMax = 2

	s.mu.Lock()
	_, err := e.QueueAP(context.Background(), s.statusLocked(), 7, nil)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// one original + two retries
	for i := 0; i < 3; i++ {
		select {
		case p := <-sent:
			if p.Control.MsgType != 7 {
				t.Fatalf("packet %d msg type %d", i, p.Control.MsgType)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for retransmission %d", i)
		}
	}
	select {
	case p := <-sent:
		t.Fatalf("unexpected retransmission after max: seq=%d", p.Control.SeqNum)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestRequestRetransmitStopsOnMatchingResponse(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.GeneralCapabilities = []uint32{1 << 11}
	s.RetransInterval = 50
	s.RetransMax = 5

	s.mu.Lock()
	_, err := e.QueueAP(context.Background(), s.statusLocked(), 7, nil)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	s.mu.Lock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = p.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	s.acknowledge(ack)
	s.mu.Unlock()

	select {
	case <-sent:
		t.Fatal("retransmitted after matching response")
	case <-time.After(200 * time.Millisecond):
	}
}
