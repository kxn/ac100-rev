package cweng

import (
	"bytes"
	"fmt"
	"net"
)

// apmngr_hdap_get_direct@548264 compares all six bytes, not the last-byte
// difference used to propose a peer MAC in the manual-add interface.
func hdapDirection(mac, peer string) uint32 {
	a, errA := net.ParseMAC(mac)
	b, errB := net.ParseMAC(peer)
	if errA != nil || errB != nil || len(a) != 6 || len(b) != 6 {
		return 0
	}
	switch bytes.Compare(a, b) {
	case -1:
		return 1
	case 1:
		return 2
	default:
		return 0
	}
}

// This Join gate runs regardless of model classification. The firmware only
// checks direction when both Board Data7 (peer) and8 (direction) are present;
// neither a model name nor an incomplete declaration creates a pair.
func validateHDAPDeclaration(ap *APEntry) error {
	if ap.HDAPPairReported && (ap.HDAPDirection == 0 || hdapDirection(ap.MAC, ap.HDAPPeerMAC) != ap.HDAPDirection) {
		return fmt.Errorf("HDAP peer declaration has an invalid direction")
	}
	return nil
}
