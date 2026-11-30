package capwap

import (
	"encoding/binary"
	"fmt"
)

// PrivImageResult is private element 0x1c, the four-byte firmware image
// result code reported on message 16.
type PrivImageResult uint32

func errImageResultLength(n int) error {
	return fmt.Errorf("capwap: image result length %d, want 4", n)
}

func ParsePrivImageResult(b []byte) (PrivImageResult, error) {
	if len(b) != 4 {
		return 0, errImageResultLength(len(b))
	}
	return PrivImageResult(binary.BigEndian.Uint32(b)), nil
}

func (v PrivImageResult) AssembleValue() []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(v))
	return b
}
