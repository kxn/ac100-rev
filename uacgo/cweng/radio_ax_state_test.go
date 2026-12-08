package cweng

import (
	"net"
	"testing"
	"uacgo/capwap"
)

func TestJoinAXDefaultsAreCurrentPacketDataAndOwnedBySnapshot(t *testing.T) {
	req, _ := capwap.NewParsedPacket(MsgJoin)
	value := []byte{0, 0, 1, 1, 0, 1, 2, 1, 0}
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0xb2, []capwap.PrivElementValue{{Type: 0xb2, Value: value}})}}
	entry, err := ParseAPEntry(req)
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(&net.UDPAddr{}, nil)
	s.apEntry = entry
	status := s.statusLocked()
	if status.RadioFeatureDefaults == nil || status.RadioFeatureDefaults.GI != 2 || status.RadioFeatureDefaults.DownlinkMUMIMO != 0 || status.RadioFeatureDefaults.UplinkMUMIMO != 1 {
		t.Fatal("current b2 was not exposed independently of model capabilities", status.RadioFeatureDefaults)
	}
	status.RadioFeatureDefaults.DownlinkMUMIMO = 1
	if s.statusLocked().RadioFeatureDefaults.DownlinkMUMIMO != 0 {
		t.Fatal("status mutation changed future Join defaults")
	}
	if entry.OfflineStatus().RadioFeatureDefaults != nil {
		t.Fatal("synthetic inventory peer inherited physical transport's b2")
	}
	req.Elements = nil
	entry, err = ParseAPEntry(req)
	if err != nil {
		t.Fatal(err)
	}
	s.apEntry = entry
	if s.statusLocked().RadioFeatureDefaults != nil {
		t.Fatal("missing b2 reused old defaults")
	}
}
