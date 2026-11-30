package capwap

import "fmt"

// SniffingStat is one 20-byte row of private 0x6e.  The vendor parser
// cw_priv_sniffing_statistics_parse @0x5c0874 reads u8, u8, six bytes,
// u8, BE32, u8: 14 wire bytes.  The 0x14 stride is only the in-memory
// struct layout, so the wire has no padding.
type SniffingStat struct {
	Kind      uint8
	Channel   uint8
	BSSID     [6]byte
	RSSI      uint8
	Timestamp uint32
	Flag      uint8
}

// PrvSniffingStatistics carries the rows of private 0x6e.
type PrvSniffingStatistics struct {
	Rows []SniffingStat
}

func ParsePrivSniffingStatistics(b []byte) (PrvSniffingStatistics, error) {
	if len(b) < 4 {
		return PrvSniffingStatistics{}, fmt.Errorf("0x6e: %d bytes", len(b))
	}
	n := int(Uint32BE(b))
	if n >= 0x1f5 {
		return PrvSniffingStatistics{}, fmt.Errorf("0x6e: count %d", n)
	}
	b = b[4:]
	if len(b) < n*14 {
		return PrvSniffingStatistics{}, fmt.Errorf("0x6e: %d rows in %d bytes", n, len(b))
	}
	out := PrvSniffingStatistics{Rows: make([]SniffingStat, n)}
	for i := 0; i < n; i++ {
		r := b[i*14:]
		out.Rows[i] = SniffingStat{
			Kind:      r[0],
			Channel:   r[1],
			BSSID:     [6]byte{r[2], r[3], r[4], r[5], r[6], r[7]},
			RSSI:      r[8],
			Timestamp: Uint32BE(r[9:]),
			Flag:      r[13],
		}
	}
	return out, nil
}
