package capwap

import (
	"encoding/binary"
	"fmt"
)

// PrivResetMask is private element 0x23: a big-endian 32-bit reset mask.
// The V4 image failure path sends mask=1 in msg 17.
type PrivResetMask uint32

func ParsePrivResetMask(b []byte) (PrivResetMask, error) {
	if len(b) != 4 {
		return 0, fmt.Errorf("capwap: reset mask length %d, want 4", len(b))
	}
	return PrivResetMask(binary.BigEndian.Uint32(b)), nil
}

func (m PrivResetMask) AssembleValue() []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(m))
	return b
}
