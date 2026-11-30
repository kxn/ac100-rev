package capwap

import "fmt"

// Private 0x40: cw_priv_ap_switch_link_parse @0x5a89e0 reads one BE32.
// 0 means standby, 1 means master.
func ParsePrivAPSwitchLink(b []byte) (uint32, error) {
	if len(b) != 4 {
		return 0, fmt.Errorf("0x40: %d bytes", len(b))
	}
	return Uint32BE(b), nil
}

// Private 0x41: cw_priv_ap_config_checksum_parse @0x5a4870 copies 16 bytes.
func ParsePrivAPConfigChecksum(b []byte) ([16]byte, error) {
	var out [16]byte
	if len(b) != 16 {
		return out, fmt.Errorf("0x41: %d bytes", len(b))
	}
	copy(out[:], b)
	return out, nil
}
