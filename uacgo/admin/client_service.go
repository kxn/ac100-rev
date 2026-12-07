package admin

import "time"

// Resolves only a committed AP configuration. Called before ClientTable.mu is
// acquired; it must not call engine/session readers (AP handlers hold a lock).
func (m *Manager) resolveClientService(apID string, radio uint8, wlan uint32) (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if wlan == 0 || wlan > 255 || m.settled[apID] == "" || m.settledVersions[apID] != m.config.Version {
		return "", ""
	}
	var id, ssid string
	for _, s := range m.config.Services {
		if !s.Enabled || s.Deleting || !serviceOptions(s).Schedule.active(time.Now()) || m.assignments[apID][s.ID][radio] != uint8(wlan) || !m.owned[apID][uint8(wlan)][radio] || !copiedWLANMatches(s, apID, radio, uint8(wlan)) {
			continue
		}
		if id != "" {
			return "", ""
		}
		id, ssid = s.ID, s.SSID
	}
	return id, ssid
}

// resolveServiceVLAN returns the committed binding VLAN for the MLO result
// subelement 0.  It mirrors resolveClientService and never touches engine
// state.  A zero VLAN is a valid untagged binding, so ok is true whenever a
// single service owns the radio/WLAN.
func (m *Manager) resolveServiceVLAN(apID string, radio uint8, wlan uint32) (uint16, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if wlan == 0 || wlan > 255 || m.settled[apID] == "" || m.settledVersions[apID] != m.config.Version {
		return 0, false
	}
	var found bool
	var vlan int
	for _, s := range m.config.Services {
		if !s.Enabled || s.Deleting || !serviceOptions(s).Schedule.active(time.Now()) || m.assignments[apID][s.ID][radio] != uint8(wlan) || !m.owned[apID][uint8(wlan)][radio] || !copiedWLANMatches(s, apID, radio, uint8(wlan)) {
			continue
		}
		if found {
			return 0, false
		}
		bound, v := binding(s, apID, radio)
		if !bound {
			continue
		}
		found = true
		vlan = v
	}
	if !found || vlan < 0 || vlan > 4094 {
		return 0, false
	}
	return uint16(vlan), true
}
