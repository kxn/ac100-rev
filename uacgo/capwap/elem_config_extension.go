package capwap

import (
	"encoding/binary"
	"fmt"
)

// PrivConfigExtension is the V4 private element 0xc0.  The vendor parser
// cw_priv_config_extension_parse@0x5bf8c4 reads u8 version, BE32 length and
// exactly length raw bytes; cw_priv_config_extension_length@0x5bf4a0 is
// length+5.
type PrivConfigExtension struct {
	Version uint8
	Payload []byte
}

func ParsePrivConfigExtension(b []byte) (PrivConfigExtension, error) {
	if len(b) < 5 {
		return PrivConfigExtension{}, fmt.Errorf("capwap: config extension length %d, want >=5", len(b))
	}
	n := binary.BigEndian.Uint32(b[1:5])
	if uint64(n) != uint64(len(b)-5) {
		return PrivConfigExtension{}, fmt.Errorf("capwap: config extension declares %d bytes, got %d", n, len(b)-5)
	}
	return PrivConfigExtension{Version: b[0], Payload: append([]byte(nil), b[5:]...)}, nil
}

func (e PrivConfigExtension) AssembleValue() []byte {
	b := make([]byte, 5+len(e.Payload))
	b[0] = e.Version
	binary.BigEndian.PutUint32(b[1:5], uint32(len(e.Payload)))
	copy(b[5:], e.Payload)
	return b
}
