package admin

import "uacgo/capwap"

// V4WLANEntries is a legacy inventory projection kept for callers/tests.
// It is not used in Config Status replies: private1e is the AP's reported
// inventory and operation2 deletes reported legacy WLANs. Desired services
// are configured by the RUN producer with their real per-AP WLAN slots.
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
