package cweng

import (
	"testing"
	"uacgo/capwap"
)

func TestAcceptedResponseCancelsQueuedRetransmitExpiry(t *testing.T) {
	for _, child := range []bool{false, true} {
		for _, result := range []uint32{0, 7} {
			e, root, _ := requestTestSession(t)
			s := root
			if child {
				s = meshTransportChildForTest(e, root)
				t.Cleanup(s.clearTimers)
			}
			p := &pendingCommand{expected: 8, done: make(chan CommandResult, 1)}
			s.pending = map[uint8]*pendingCommand{19: p}
			ack, _ := capwap.NewParsedPacket(8)
			ack.Control.SeqNum = 19
			ack.Elements = []capwap.Element{{Type: 0x21, Value: capwap.AppendUint32BE(nil, result)}}
			// The original response path has already accepted this sequence
			// and stopped its timer; a queued Go timeout must now be inert.
			e.handleSessionPacket(s, ack, ack.Assemble())
			if e.expirePendingCommand(s, p) || root.dead || s.dead || e.acData.RetransTimeout.Load() != 0 {
				t.Fatal("accepted response lost to queued timeout", child, result)
			}
			select {
			case got := <-p.done:
				if got.Result == nil || *got.Result != result {
					t.Fatal(got)
				}
			default:
				t.Fatal("accepted response was discarded")
			}
		}
	}
}

func TestUnmatchedResponseDoesNotCancelPhysicalRetransmitExpiry(t *testing.T) {
	e, root, _ := requestTestSession(t)
	s := meshTransportChildForTest(e, root)
	t.Cleanup(s.clearTimers)
	p := &pendingCommand{expected: 8, done: make(chan CommandResult, 1)}
	s.pending = map[uint8]*pendingCommand{19: p}
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = 18
	ack.Elements = []capwap.Element{{Type: 0x21, Value: capwap.AppendUint32BE(nil, 0)}}
	e.handleSessionPacket(s, ack, ack.Assemble())
	if !e.expirePendingCommand(s, p) || !root.dead || e.acData.RetransTimeout.Load() != 1 {
		t.Fatal("unmatched ACK protected an unanswered physical transaction")
	}
}
