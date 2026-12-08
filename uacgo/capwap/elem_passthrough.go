package capwap

import "fmt"

// PrivPassthrough is private 0xa5, parsed by
// cw_priv_two_way_passthrough_general_info_request_parse @0x5ca370:
// four bytes, BE32 value, BE32 length, then length raw bytes.
type PrivPassthrough struct {
	Header [4]byte
	Value  uint32
	Data   []byte
}

func (p PrivPassthrough) AssembleValue() []byte {
	b := AppendUint32BE(append([]byte{}, p.Header[:]...), p.Value)
	b = AppendUint32BE(b, uint32(len(p.Data)))
	return append(b, p.Data...)
}

func ParsePrivPassthrough(b []byte) (PrivPassthrough, error) {
	if len(b) < 12 {
		return PrivPassthrough{}, fmt.Errorf("0xa5: %d bytes", len(b))
	}
	n := int(Uint32BE(b[8:]))
	if n != len(b)-12 {
		return PrivPassthrough{}, fmt.Errorf("0xa5: len %d in %d bytes", n, len(b)-12)
	}
	out := PrivPassthrough{Value: Uint32BE(b[4:])}
	copy(out.Header[:], b[:4])
	out.Data = append([]byte{}, b[12:]...)
	return out, nil
}
