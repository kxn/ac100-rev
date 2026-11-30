package capwap

// PrivFrameStat is the V4 private 0x0e frame-statistics report.
// cw_priv_frame_stat_parse @0x5b1c68: radio, three opaque bytes, then 30
// big-endian counters (124 bytes total).
type PrivFrameStat struct {
	Radio    uint8
	Reserved [3]byte
	Counters [30]uint32
}

const privFrameStatLen = 1 + 3 + 30*4

// AssembleValue serializes the 124-byte wire form.
func (p PrivFrameStat) AssembleValue() []byte {
	b := []byte{p.Radio}
	b = append(b, p.Reserved[:]...)
	for _, v := range p.Counters {
		b = AppendUint32BE(b, v)
	}
	return b
}

// ParsePrivFrameStat decodes the fixed 124-byte wire form.
func ParsePrivFrameStat(v []byte) (*PrivFrameStat, error) {
	if len(v) != privFrameStatLen {
		return nil, ErrShortPacket
	}
	if v[0] >= 0x20 {
		return nil, ErrLenMismatch
	}
	p := &PrivFrameStat{Radio: v[0]}
	copy(p.Reserved[:], v[1:4])
	for i := range p.Counters {
		p.Counters[i] = Uint32BE(v[4+i*4:])
	}
	return p, nil
}
