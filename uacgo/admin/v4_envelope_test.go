package admin

import (
	"encoding/binary"
	"testing"

	"uacgo/capwap"
)

// Official V4 roaming producers differ by message: 0x55/0x66/0xc0/0x57 put
// zero in the outer vendor/field pair while 0x9d keeps 0x12345678/0x9d. The
// private TLV type always carries the real element id; legacy config elements
// retain vendor 0x12345678 and field == type.
func TestV4PrivateEnvelopeHeadersPerProducer(t *testing.T) {
	check := func(name string, el capwap.Element, vendor uint32, field, typ uint16) {
		if el.Type != 0x25 || len(el.Value) < 10 {
			t.Fatalf("%s: not a vendor envelope: %#v", name, el)
		}
		if got := binary.BigEndian.Uint32(el.Value[:4]); got != vendor {
			t.Fatalf("%s: vendor=%#x want %#x", name, got, vendor)
		}
		if got := binary.BigEndian.Uint16(el.Value[4:6]); got != field {
			t.Fatalf("%s: header field=%#x want %#x", name, got, field)
		}
		if got := binary.BigEndian.Uint16(el.Value[6:8]); got != typ {
			t.Fatalf("%s: private type=%#x want %#x", name, got, typ)
		}
	}
	for _, typ := range []uint16{0x55, 0x66, 0xc0, 0x57} {
		check("zero header", privateZeroHeaderSetting(typ, []byte{1}), 0, 0, typ)
	}
	check("silence", privateSetting(0x9d, []byte{1}), 0x12345678, 0x9d, 0x9d)
	check("private setting", privateSetting(0x39, []byte{1}), 0x12345678, 0x39, 0x39)
	check("band navigation", (BandNavigation{Enabled: true}).element(), 0x12345678, 0x3a, 0x3a)
}
