package capwap

import "fmt"

// PrivTimeSync is private 0x8d: cw_priv_time_sync_parse @0x5c9840 reads
// the AP's Unix time followed by the allowed skew in seconds.
type PrivTimeSync struct {
	APTime    uint32
	Threshold uint32
}

func ParsePrivTimeSync(b []byte) (PrivTimeSync, error) {
	if len(b) != 8 {
		return PrivTimeSync{}, fmt.Errorf("0x8d: %d bytes", len(b))
	}
	return PrivTimeSync{APTime: Uint32BE(b), Threshold: Uint32BE(b[4:])}, nil
}
