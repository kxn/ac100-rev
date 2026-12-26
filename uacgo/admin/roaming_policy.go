package admin

import (
	"time"
	"uacgo/mobility"
)

type roamingParameters struct {
	Settings RoamSettings
	Mode     int
	Strategy uint8
}

func roamingParametersFor(ap string, cfg Config) roamingParameters {
	strategy := uint8(mobility.FirmwareStrategy)
	// Enabling balancing changes the 0x57 strategy byte from 2 to 1.
	if rule := balanceFor(cfg.Mobility, ap, cfg); rule != nil && rule.Enabled {
		strategy = 1
	}
	settings := roamingFor(cfg.Mobility, ap, cfg)
	// Statistics use the separate startup cache, not the private57 record.
	settings.Statistics, settings.StatisticsInterval = false, 0
	return roamingParameters{settings, actualMobilityMode(cfg), strategy}
}

func (p roamingParameters) wire() []byte {
	b := p.Settings.wire(p.Mode)
	b[20] = p.Strategy
	return b
}

func mobilityPolicyVersion(Config) string          { return "v4" }
func mobilityPolicyReference(Config) string        { return v4ModeSource }
func admissionResultCodes(Config) (uint32, uint32) { return 0x25, 0x25 }

func (m *Manager) selectRoamingLocked(ap string, radio uint8, mac [6]byte, currentRSSI int8, currentRate int, settings RoamSettings, neighbors []mobility.Candidate) []mobility.Candidate {
	observer, decision := m.selectionObserver(ap, radio, mac, currentRSSI, currentRate, settings, neighbors)
	finish := func(rows []mobility.Candidate) []mobility.Candidate {
		m.event("roaming.selection_result", "decision_id", decision, "ap_id", ap, "client", eventMAC(mac), "selected_count", len(rows))
		return rows
	}
	band := radioBand(m.known[ap], radio)
	if band < 0 {
		band = 0
	}
	selection := mobility.V4Selection{Observe: observer, CurrentRSSI: currentRSSI, CurrentBand: band, ActualMode: actualMobilityMode(m.config), ThresholdType2G: settings.Band2G.Type, ThresholdType5G: settings.Band5G.Type, RSSI2G: int8(settings.Band2G.RSSI), RSSI5G: int8(settings.Band5G.RSSI), Difference: uint8(settings.Difference)}
	return finish(selection.Select(neighbors, func(n mobility.Candidate) bool {
		return m.pseudoAssociationLocked(n, mac)
	}))
}

// V4 pseudo-association checks the strict radio count before the service
// and registered balancing callbacks. Unlike a real reassociation, a full
// radio does not exempt this MAC if it already has a row there. Balancing
// can consume a rejection attempt; this call never associates the station.
// Excluded authentication/Portal callbacks are outside this application.
func (m *Manager) pseudoAssociationLocked(n mobility.Candidate, mac [6]byte) bool {
	limit := m.radioCapacityLimitLocked(n.AP, n.Radio)
	count, _ := m.clients.RadioCount(n.AP, n.Radio)
	if limit <= 0 || count >= limit || !m.admitStationLocked(n.AP, n.Radio, n.WLAN) {
		m.event("roaming.pseudo_association", "ap_id", n.AP, "radio", n.Radio, "client", eventMAC(mac), "allowed", false, "reason", "capacity_or_service_unavailable", "radio_clients", count, "radio_limit", limit)
		return false
	}
	role := roamingRole(m.known[n.AP])
	if role > 4 && role != 6 && role != 8 {
		return true // Original balance callback skips non-AP roles.
	}
	return m.balanceAdmission(n.AP, mac, time.Now())
}
