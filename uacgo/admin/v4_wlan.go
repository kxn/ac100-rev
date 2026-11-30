package admin

import "uacgo/capwap"

// V4WLANEntries supplies the live WLAN list carried by Config Status
// (private 0x1e). The vendor builds this from the wserv table; the Go
// controller previously emitted the fixture's SSID list, which put a
// phantom SSID on every AP. Each enabled service contributes one entry per
// selected radio, with the 32-byte fixed-width SSID field.
func (m *Manager) V4WLANEntries() []capwap.PrivWlanEntry {
	m.mu.Lock()
	cfg := m.config
	m.mu.Unlock()

	var out []capwap.PrivWlanEntry
	for _, s := range cfg.Services {
		if !s.Enabled || s.SSID == "" {
			continue
		}
		encoded, err := serviceSSID(s)
		if err != nil {
			continue
		}
		ssid := make([]byte, 32)
		copy(ssid, encoded)
		radios := s.Radios
		if len(radios) == 0 {
			radios = RadioList{1}
		}
		for _, radio := range radios {
			if radio == 0 {
				continue
			}
			out = append(out, capwap.PrivWlanEntry{RadioID: radio, SSID: append([]byte(nil), ssid...)})
		}
	}
	return out
}
