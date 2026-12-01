package capwap

import (
	"encoding/binary"
	"fmt"
)

// PrivRetransmit is the V4 0x86 AP retransmission parameter:
//
//	u8  max retries
//	u8  reserved
//	u16 interval (seconds)
//	u8  mode
type PrivRetransmit struct {
	MaxRetries uint8
	Reserved   uint8
	Interval   uint16
	Mode       uint8
}

func ParsePrivRetransmit(b []byte) (PrivRetransmit, error) {
	if len(b) != 5 {
		return PrivRetransmit{}, fmt.Errorf("private 0x86: length %d, want 5", len(b))
	}
	return PrivRetransmit{
		MaxRetries: b[0],
		Reserved:   b[1],
		Interval:   binary.BigEndian.Uint16(b[2:4]),
		Mode:       b[4],
	}, nil
}

func (p PrivRetransmit) AssembleValue() []byte {
	b := make([]byte, 5)
	b[0] = p.MaxRetries
	b[1] = p.Reserved
	binary.BigEndian.PutUint16(b[2:4], p.Interval)
	b[4] = p.Mode
	return b
}
