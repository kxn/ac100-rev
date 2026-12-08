package admin

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestRateEncodingMatchesVendorCapture(t *testing.T) {
	want, err := os.ReadFile("../data/rate-default.bin")
	if err != nil {
		t.Fatal(err)
	}
	p := defaultRatePolicy()
	if err = validateRates(p); err != nil {
		t.Fatal(err)
	}
	if got := legacyRateValue(p, 1); !bytes.Equal(got, want) {
		t.Fatalf("vendor capture mismatch\ngot %x\nwant%x", got, want)
	}
	p.A.Supported = append(p.A.Supported, 6)
	if validateRates(p) == nil {
		t.Fatal("overlapping basic/supported accepted")
	}
	p = defaultRatePolicy()
	p.AX.Supported = 24
	if validateRates(p) == nil {
		t.Fatal("invalid AX index accepted")
	}
}
func TestRateEncodersShareOriginalAXCapabilityGate(t *testing.T) {
	for _, band := range []string{"2.4 GHz", "5 GHz", "6 GHz"} {
		for _, radioAX := range []bool{false, true} {
			for _, main70 := range []bool{false, true} {
				c := cweng.RadioCapability{RadioID: 1, Band: band, MaxClients: 64, SupportAC: true, SupportAX: radioAX}
				ap := cweng.APStatus{Capabilities: []cweng.RadioCapability{c}}
				if main70 {
					ap.GeneralCapabilities = []uint32{0, 0, 1 << 6}
				}
				a := defaultRadioAdvanced(c)
				for _, els := range [][]capwap.Element{radioRateElements(defaultRatePolicy(), ap, c), advancedRadioElements(RadioSetting{Radio: 1, Advanced: &a}, ap, c, defaultRatePolicy())} {
					ac, ax := false, false
					for _, el := range els {
						if el.Type != 0x25 || len(el.Value) < 10 {
							continue
						}
						switch binary.BigEndian.Uint16(el.Value[6:]) {
						case 0x2b:
							ac = true
						case 0xa0:
							ax = true
						}
					}
					if ax != main70 || ac != (band == "5 GHz") {
						t.Fatalf("band=%s radioAX=%v main70=%v: AC=%v AX=%v", band, radioAX, main70, ac, ax)
					}
				}
			}
		}
	}
}
