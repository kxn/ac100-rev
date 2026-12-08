package cweng

import (
	"bytes"
	"fmt"
	"net"
	"strings"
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

// ResolveHDAP uses the same selected model as radio metadata. A current
// private51 report, including its absent/false HDAP bit, is authoritative.
// Names and membership in multi_ap_list are not HDAP classification.
func (db *APDB) ResolveHDAP(ap *APEntry) {
	if ap.hdapModelReported {
		return
	}
	ap.HDAPModel = false
	match := func(model APDBModel) {
		for _, hw := range model.Models {
			if hw.HWVer == ap.HardwareVersion {
				ap.HDAPModel = model.HDAPModel
				return
			}
		}
	}
	if model, ok := db.negotiatedModel(ap.ModelID, ap.FirmwareID); ok {
		if model.HardwareID == "" || ap.HardwareID == "" || strings.EqualFold(model.HardwareID, ap.HardwareID) {
			match(model)
		}
		return
	}
	for _, model := range db.Models() {
		if model.ID == uint64(ap.ModelID) {
			match(model)
			return
		}
	}
}

// OfflineStatus describes an inventory record with no physical transport.
// ConnectionTime is its creation generation until that peer actually Joins.
func (ap *APEntry) OfflineStatus() APStatus {
	s := &Session{Addr: &net.UDPAddr{}, apEntry: ap, Created: ap.ConnectionTime}
	v := s.statusLocked()
	// A synthesized peer inventory entry did not send this transport's b2.
	v.RadioFeatureDefaults = nil
	v.Encapsulated = ap.Encapsulated
	v.liveSession, v.Address, v.Online, v.State = nil, "", false, "OFFLINE"
	return v
}
