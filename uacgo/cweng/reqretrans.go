package cweng

import (
	"context"
	"time"

	"uacgo/capwap"
)

// sendRequestRetransmitLocked mirrors cw_ac_retransmit_timer_start: it sends
// one copy now and, when the AP advertises retransmission support, re-arms a
// per-session timer that doubles the interval (3s, 6s, ... 60s).
// The caller must hold s.mu.
func (e *Engine) sendRequestRetransmitLocked(s *Session, msgType uint32, elements []capwap.Element) (uint8, error) {
	p, err := capwap.NewParsedPacket(msgType)
	if err != nil {
		return 0, err
	}
	s.OutSeq++
	if s.OutSeq == 0 {
		s.OutSeq++
	}
	seq := s.OutSeq
	p.Control.SeqNum = seq
	p.Elements = elements
	packet := p.Assemble()
	if err := e.sendSession(s, packet); err != nil {
		return seq, err
	}
	s.stopReqRetransmitLocked(0)

	interval := time.Duration(s.RetransInterval) * time.Millisecond
	if interval <= 0 {
		interval = 3 * time.Second
	}
	max := s.RetransMax
	if max <= 0 {
		max = 5
	}
	s.reqPacket = append([]byte(nil), packet...)
	s.reqSeq = seq
	s.reqRetries = 0
	s.reqMax = max
	s.reqInterval = interval

	// ac_send_packet_retrans_need: V4 msg7 retransmission requires AP
	// capability word0 bit 11 (0x800).
	if s.apEntry == nil || !s.apEntry.HasCapability(11) {
		return seq, nil
	}
	s.reqTimer = time.AfterFunc(interval, func() { e.reqRetransmitFire(s, seq) })
	return seq, nil
}

func (e *Engine) reqRetransmitFire(s *Session, seq uint8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead || s.reqTimer == nil || s.reqSeq != seq {
		return
	}
	if s.reqRetries >= s.reqMax {
		s.clearReqRetransmitLocked()
		e.Events.Context(context.Background(), "tdcp.retransmit_exhausted", "ap_id", sessionID(s), "sequence", seq)
		_ = s.processEvent(&Event{ID: EventTimeout, Timer: TimerRetransmit})
		return
	}
	s.reqRetries++
	if err := e.sendSession(s, s.reqPacket); err != nil {
		s.clearReqRetransmitLocked()
		return
	}
	interval := s.reqInterval * 2
	if interval > 60*time.Second {
		interval = 60 * time.Second
	}
	s.reqInterval = interval
	s.reqTimer = time.AfterFunc(interval, func() { e.reqRetransmitFire(s, seq) })
}

// stopReqRetransmitLocked cancels the pending outgoing request timer when the
// response with the matching CAPWAP sequence arrives.
// The caller must hold s.mu.
func (s *Session) stopReqRetransmitLocked(seq uint8) {
	if s.reqTimer != nil && s.reqSeq == seq {
		s.clearReqRetransmitLocked()
	}
}

func (s *Session) clearReqRetransmitLocked() {
	if s.reqTimer != nil {
		s.reqTimer.Stop()
		s.reqTimer = nil
	}
	s.reqPacket = nil
	s.reqSeq = 0
	s.reqRetries = 0
}
