package cweng

import (
	"bytes"
	"testing"
	"time"
	"uacgo/capwap"
)

// ac_msg_handle@59270c stores a response without arming a retransmit timer.
// A duplicate request alone replays it, without running the listeners again.
func TestResponseRetransmit(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.RetransInterval, s.RetransMax = 10, 5
	calls := 0
	e.Register(13, 1, "echo", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { calls++; return true })
	req, _ := capwap.NewParsedPacket(13)
	req.Control.SeqNum = 1
	e.handleSessionPacket(s, req, req.Assemble())
	first := <-sent
	select {
	case <-sent:
		t.Fatal("response retransmitted without an AP request")
	case <-time.After(50 * time.Millisecond):
	}
	e.handleSessionPacket(s, req, req.Assemble())
	replayed := <-sent
	if calls != 1 || !bytes.Equal(first.Assemble(), replayed.Assemble()) {
		t.Fatal("duplicate request did not replay the same cached response")
	}
}
