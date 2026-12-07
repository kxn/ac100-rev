package cweng

import "encoding/binary"

// rcInf@74feb8 +17c8 contains 40 {u32 channel,u32 maxPower} entries.
// The V4 RD event listener@6143f0 searches this controller table, independently
// of the AP's advertised channel list. The last two entries are empty.
// All populated entries in the reference have a power ceiling of 50.
func v4ObservedChannel(channel uint8) bool {
	return channel >= 1 && channel <= 13 ||
		channel >= 36 && channel <= 64 && channel%4 == 0 ||
		channel >= 100 && channel <= 144 && channel%4 == 0 ||
		channel >= 149 && channel <= 165 && channel%4 == 1
}

func parseRadioObservation(s *Session, b []byte) (RadioStatus, bool) {
	if len(b) != 5 || b[0] == 0 || b[0] >= 32 || b[1] >= 14 {
		return RadioStatus{}, false
	}
	channel := b[2]
	if channel == 255 {
		channel = 0
	}
	power := binary.BigEndian.Uint16(b[3:])
	if channel != 0 && (!v4ObservedChannel(channel) || power > 50) {
		return RadioStatus{}, false
	}
	if ap := s.apEntry; ap != nil {
		if ap.RadioCount > 0 && int(b[0]) > ap.RadioCount {
			return RadioStatus{}, false
		}
		// apdb_get_radio_by_id must succeed before the original updates RD
		// state. The same lookup is used for model and negotiated metadata.
		found := false
		for _, radio := range ap.Capabilities {
			if radio.RadioID != b[0] {
				continue
			}
			found = true
			limit := radio.ProtocolMaxPower
			if limit == 0 {
				limit = radio.MaxPower
			}
			if int(power) > limit {
				return RadioStatus{}, false
			}
			break
		}
		if !found {
			return RadioStatus{}, false
		}
	}
	return RadioStatus{Radio: b[0], Mode: b[1], Channel: channel, Power: power}, true
}
