package admin

import (
	"encoding/binary"
	"strings"

	"uacgo/cweng"
)

// adminWservice adapts the persisted service configuration to the V4
// wserv/rdmngr handlers. Radio advance parameters are intentionally not
// synthesized here: they are per-AP settings, not global service settings.
type adminWservice struct{ m *Manager }

func (a adminWservice) WlanServices() []cweng.WlanService {
	cfg := a.m.snapshot()
	var out []cweng.WlanService
	for _, s := range cfg.Services {
		if !s.Enabled || s.Deleting {
			continue
		}
		ssid, err := serviceSSID(s)
		if err != nil || len(ssid) < 1 || len(ssid) > 32 {
			continue
		}
		o := serviceOptions(s)
		opt, tail, ok := wserviceSecurity(s, o)
		if !ok {
			continue
		}
		radios := s.Radios
		if len(radios) == 0 {
			radios = []uint8{1, 2}
		}
		for _, radio := range radios {
			if radio == 0 {
				continue
			}
			var ssidField [32]byte
			copy(ssidField[:], ssid)
			out = append(out, cweng.WlanService{
				WservID: s.WLAN,
				RadioID: radio,
				SSID:    ssidField,
				Para: cweng.PrivWsrvParaFields{
					A: radio,
					B: s.WLAN,
					C: uint16(o.VLAN),
					D: 10000,
					F: boolByte(o.Isolate),
					G: opt,
				},
				Tail: tail,
			})
		}
	}
	return out
}

// Radios is intentionally empty for the admin adapter. Building per-AP
// radio parameters here needs Engine.APs(), but Wservice handlers already run
// under handleSessionPacket's session lock; APs() re-locks the same session
// and deadlocks. A future implementation must receive a pre-built snapshot
// from the handler instead of calling APs() here.
func (adminWservice) Radios() []cweng.RadioConfig { return nil }

func boolByte(v bool) uint8 {
	if v {
		return 1
	}
	return 0
}

// wserviceSecurity maps the admin service options to the V4 wsrv-para
// security option and its optional tail. Only open and PSK are emitted until
// the enterprise/WEP payloads have been verified against the binary.
func wserviceSecurity(s Service, o WirelessOptions) (uint8, []byte, bool) {
	sec := strings.ToLower(strings.TrimSpace(s.Security))
	switch sec {
	case "", "open", "none":
		return 0, nil, true
	case "wpa-psk":
		return 1, pskTail(s.Passphrase, o), validPSK(s.Passphrase)
	case "wpa2-psk", "wpa-wpa2-psk":
		return 4, pskTail(s.Passphrase, o), validPSK(s.Passphrase)
	default:
		return 0, nil, false
	}
}

func validPSK(pass string) bool {
	n := len([]byte(pass))
	return n >= 8 && n <= 63
}

func pskTail(pass string, o WirelessOptions) []byte {
	auth := o.Auth
	if auth == 0 {
		auth = 2
	}
	cipher := o.Cipher
	if cipher == 0 {
		cipher = 2
	}
	key := []byte(pass)
	out := make([]byte, 8, 8+len(key))
	out[0] = byte(auth)
	out[1] = byte(cipher)
	binary.BigEndian.PutUint32(out[2:6], uint32(o.KeyUpdate))
	binary.BigEndian.PutUint16(out[6:8], uint16(len(key)))
	return append(out, key...)
}
