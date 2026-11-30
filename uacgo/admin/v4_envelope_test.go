package admin

import (
	"encoding/binary"
	"testing"

	"uacgo/capwap"
)

// The V4 fixtures carry vendor 0x12345678 followed by a field equal to the
// private TLV type (cw_join_rsp, cw_cfg_rsp, cw_cfg_update_req). The AP's
// CWParseVendorPayload keys on that pair; leaving the field at zero was a
// mismatch that happened to be tolerated by 3007 firmware.
func TestV4PrivateEnvelopesCarryTypeInVendorField(t *testing.T) {
	check := func(name string, el capwap.Element) {
		if el.Type != 0x25 || len(el.Value) < 8 {
			t.Fatalf("%s: not a vendor envelope: %#v", name, el)
		}
		field := binary.BigEndian.Uint16(el.Value[4:6])
		typ := binary.BigEndian.Uint16(el.Value[6:8])
		if field != typ {
			t.Fatalf("%s: vendor field=%#x private type=%#x", name, field, typ)
		}
	}
	check("private setting", privateSetting(0x39, []byte{1}))
	check("band navigation", (BandNavigation{Enabled: true}).element())
}
