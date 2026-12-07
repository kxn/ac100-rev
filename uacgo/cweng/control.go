package cweng

import (
	"context"
	"encoding/binary"
	"errors"

	"uacgo/capwap"
)

// AC-initiated control flows, byte-exact per the vendor send functions.

// SendLED mirrors apmngr_pkt_led_pkt_send @0x55aec4: Configuration Update
// Request (msg 7) with one vendor envelope (vendor id 0, field 0) carrying
// private element 0x39 "ap led op" = u32(0|1).
func (e *Engine) SendLED(s *Session, on bool) error {
	v := uint32(0)
	if on {
		v = 1
	}
	return e.sendACRequest(s, capwap.MsgConfigurationUpdateRequest,
		capwap.PrivElementValue{Type: 0x39, Value: encodeU32(v)})
}

// SendReset mirrors apmngr_pkt_reset_pkt_send @0x55ad74: Reset Request
// (msg 17). mode 1 = reboot (no elements), mode 2 = envelope 0x23 = u32 1,
// mode 3 = envelope 0x23 = u32 3; mode > 3 rejected.
func (e *Engine) SendReset(s *Session, mode uint32) error {
	if mode > 3 || mode == 0 {
		return ErrBadResetMode
	}
	var privs []capwap.PrivElementValue
	if mode >= 2 {
		val := uint32(3)
		if mode == 2 {
			val = 1
		}
		privs = append(privs, capwap.PrivElementValue{Type: 0x23, Value: encodeU32(val)})
	}
	return e.sendACRequest(s, capwap.MsgResetRequest, privs...)
}

// SendConfigUpdate sends a generic Configuration Update Request (msg 7) with
// verbatim envelope values (the vendor builds 0x08 radio / 0x0a rate payloads
// from config; callers pass the same bytes here).
func (e *Engine) SendConfigUpdate(s *Session, envelopeValues [][]byte) error {
	var privs []capwap.PrivElementValue
	for _, v := range envelopeValues {
		privs = append(privs, capwap.PrivElementValue{Type: 0xffff, Value: v, Raw: true})
	}
	return e.sendACRequest(s, capwap.MsgConfigurationUpdateRequest, privs...)
}

// The vendor API submits an immutable request to the worker, rather than
// writing directly from a policy/timer caller. All control helpers therefore
// share ACK tracking, session pinning, fragmentation and DTLS validation.
func (e *Engine) sendACRequest(s *Session, msgType uint32, privs ...capwap.PrivElementValue) error {
	var elements []capwap.Element
	for _, p := range privs {
		if p.Raw {
			elements = append(elements, capwap.Element{Type: 0x25, Value: append([]byte(nil), p.Value...)})
		} else {
			elements = append(elements, vendorElement(p.Type, p.Value))
		}
	}
	return e.queueSessionRequest(s, msgType, elements)
}
func (e *Engine) queueSessionRequest(s *Session, kind uint32, elements []capwap.Element) error {
	if s == nil {
		return errors.New("missing AP session")
	}
	s.mu.Lock()
	ap := s.statusLocked()
	s.mu.Unlock()
	_, err := e.QueueAP(context.Background(), ap, kind, elements)
	return err
}

func encodeU32(v uint32) []byte {
	return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
}

var _ = binary.BigEndian

// ErrBadResetMode mirrors apmngr_pkt_reset_pkt_send: mode must be 1..3.
var ErrBadResetMode = errorString("reset mode must be 1, 2 or 3")

type errorString string

func (e errorString) Error() string { return string(e) }
