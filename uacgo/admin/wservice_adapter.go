package admin

import (
	"encoding/binary"
	"strings"

	"uacgo/capwap"
	"uacgo/cweng"
)

// adminWservice is a legacy encoding projection kept for compatibility tests.
// Production Join/Config replies do not query it; desired RF/WLAN settings
// are sent by Manager.reconcileAP after RUN/master entry.
type adminWservice struct{ m *Manager }

func (a adminWservice) WlanServices(st cweng.APStatus) []cweng.WlanService {
	cfg := a.m.snapshot()
	var out []cweng.WlanService
	for _, s := range cfg.Services {
		if !s.Enabled || s.Deleting || !serviceTargetsAP(cfg, s, st) {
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
			allowed, vlan := binding(s, st.ID, radio)
			if !allowed {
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
					C: uint16(vlan),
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

// serviceTargetsAP applies the service's AP/group selectors. An empty AP list
// and empty group list mean "all APs", matching the admin UI semantics.
func serviceTargetsAP(cfg Config, s Service, st cweng.APStatus) bool {
	if b, ok := apServiceBinding(s, st.ID); ok {
		return len(b.Radios) > 0
	}
	if len(s.APs) > 0 {
		match := false
		for _, id := range s.APs {
			if strings.EqualFold(id, st.ID) || strings.EqualFold(id, st.MAC) || strings.EqualFold(id, st.Name) {
				match = true
				break
			}
		}
		if !match {
			return false
		}
	}
	if len(s.Groups) > 0 {
		group := apGroupFor(cfg, st)
		match := false
		for _, id := range s.Groups {
			if strings.EqualFold(id, group) {
				match = true
				break
			}
		}
		if !match {
			return false
		}
	}
	return true
}

func apGroupFor(cfg Config, st cweng.APStatus) string {
	for _, p := range cfg.APProfiles {
		if strings.EqualFold(p.AP, st.ID) || strings.EqualFold(p.AP, st.MAC) || strings.EqualFold(p.AP, st.Name) {
			return p.Group
		}
	}
	return ""
}

// Radios builds this AP's rdmngr parameters from the snapshot passed by the
// handler. The handler already holds the session lock, so this must not call
// Engine.APs().
func (a adminWservice) Radios(st cweng.APStatus) []cweng.RadioConfig {
	if st.ID == "" {
		return nil
	}
	cfg := a.m.snapshot()
	settings := effectiveRadioConfig(cfg, st).Radios
	byRadio := make(map[uint8]RadioSetting, len(settings))
	for _, r := range settings {
		if r.AP == st.ID {
			byRadio[r.Radio] = r
		}
	}
	var out []cweng.RadioConfig
	for _, c := range st.Capabilities {
		r, ok := byRadio[c.RadioID]
		if !ok {
			r = defaultAPRadio(st, c)
		}
		rc := cweng.RadioConfig{RadioID: c.RadioID}
		for _, el := range advancedRadioElements(r, st, c, effectiveRatePolicy(cfg, st)) {
			if el.Type != 0x0025 {
				continue
			}
			raw, ok := privateEnvelopeValue(el.Value, 0x08)
			if !ok {
				continue
			}
			adv, err := capwap.ParsePrivAdvRdPara(raw)
			if err == nil {
				rc.AdvRd = *adv
				rc.HasAdv = true
			}
		}
		if rate, err := capwap.ParsePrivRate(legacyRateValue(effectiveRatePolicy(cfg, st), c.RadioID)); err == nil {
			rc.Rate = *rate
		}
		out = append(out, rc)
	}
	return out
}

func privateEnvelopeValue(v []byte, typ uint16) ([]byte, bool) {
	// Production V4 roaming controls use header vendor/field 0,0 (or
	// 0x12345678,0x9d for silence). Dispatch must use the private TLV type at
	// [6:8], not the outer field, which only equals typ in legacy fixtures.
	if len(v) < 10 || binary.BigEndian.Uint16(v[6:8]) != typ {
		return nil, false
	}
	n := int(binary.BigEndian.Uint16(v[8:10]))
	if 10+n > len(v) {
		return nil, false
	}
	return v[10 : 10+n], true
}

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
