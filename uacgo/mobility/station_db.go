package mobility

import "time"

// V6 statistics entries retain PHY/neighbor facts across a short disconnect.
// _stats_sta_deassoc_cb @7b42b4 sets deletion to now+905s (900 @8f5630,
// plus5); _stats_sta_idle_timer_handle @7a9b48 sweeps every60s. Association
// @7ae310 cancels deletion without clearing accumulated PHY capabilities.
type StationDB struct {
	entries   map[MAC]*stationFacts
	neighbors RSSINeighbors
	nextSweep time.Time
}
type stationFacts struct {
	StatisticsReady      bool // DB flag2, separate from retained per-band PHY maxima
	Capabilities         StationCapabilities
	DeleteAt             time.Time
	AP                   string
	Connection           time.Time
	Radio, WLAN          uint8
	Upstream, Downstream uint32
}

func (s *StationDB) Start(now time.Time) {
	if s.nextSweep.IsZero() {
		s.nextSweep = now.Add(time.Minute)
	}
}
func (s *StationDB) Tick(now time.Time) {
	s.Start(now)
	if now.Before(s.nextSweep) {
		return
	}
	for mac, entry := range s.entries {
		if !entry.DeleteAt.IsZero() && !entry.DeleteAt.After(now) {
			delete(s.entries, mac)
			s.neighbors.ForgetStation(mac)
		}
	}
	s.nextSweep = now.Add(time.Minute)
}
func (s *StationDB) Associate(mac MAC, now time.Time) {
	s.Tick(now)
	if s.entries == nil {
		s.entries = map[MAC]*stationFacts{}
	}
	if s.entries[mac] == nil {
		s.entries[mac] = &stationFacts{Upstream: ^uint32(0), Downstream: ^uint32(0)}
	}
	s.entries[mac].DeleteAt = time.Time{}
}

// V4 update_cnt_target relocates an existing statistics row without
// clearing rates. Idle rows remain in the same905-second/60-second sweep
// lifecycle as the PHY facts; unknown-rate sentinels count as active.
func (s *StationDB) AssociateAt(mac MAC, ap string, now time.Time) {
	s.Associate(mac, now)
	s.entries[mac].AP = ap
}

func (s *StationDB) AssociateLocation(mac MAC, ap string, connection time.Time, radio, wlan uint8, now time.Time) {
	s.AssociateAt(mac, ap, now)
	e := s.entries[mac]
	e.Connection, e.Radio, e.WLAN = connection, radio, wlan
}

// Go intentionally resets retained rows by their real location. The V4
// _stats_sta_{ap,rd,ssid}_leave_handle leaves describe that scope, but the
// async wrappers pass &heap_pointer and the leaves read its address bytes.
// This safe scoped behavior is a disclosed Go difference, not full-path
// firmware equivalence (audit_indirect_timer_paths.py). Zero radio/WLAN
// selects the AP/radio respectively; connection pins the Go epoch.
func (s *StationDB) DisconnectLocation(ap string, connection time.Time, radio, wlan uint8, now time.Time) {
	s.Tick(now)
	for _, e := range s.entries {
		if e.AP == ap && e.Connection.Equal(connection) && (radio == 0 || e.Radio == radio) && (wlan == 0 || e.WLAN == wlan) {
			e.DeleteAt, e.StatisticsReady = now.Add(905*time.Second), false
		}
	}
}
func (s *StationDB) ObserveActivity(mac MAC, upstream, downstream uint32) {
	if e := s.entries[mac]; e != nil {
		e.Upstream, e.Downstream = upstream, downstream
	}
}
func (s *StationDB) ActiveStationsOnAP(ap string, now time.Time) int {
	s.Tick(now)
	n := 0
	for _, e := range s.entries {
		if e.AP == ap && (e.Upstream > 1 || e.Downstream > 1) {
			n++
		}
	}
	return n
}
func (s *StationDB) Disconnect(mac MAC, now time.Time) {
	s.Tick(now)
	if e := s.entries[mac]; e != nil {
		e.DeleteAt = now.Add(905 * time.Second)
		e.StatisticsReady = false
	}
}
func (s *StationDB) Observe(mac MAC, band int, word uint32, width int8) {
	if e := s.entries[mac]; e != nil {
		e.Capabilities.Observe(band, word, width)
		e.StatisticsReady = true
	}
}

// stats_db_sta_get(...,0) requires current statistics flag2; retained PHY
// maxima alone do not become usable again at update_cnt_target/association.
func (s *StationDB) Capabilities(mac MAC) StationCapabilities {
	if e := s.entries[mac]; e != nil && e.StatisticsReady {
		return e.Capabilities
	}
	return StationCapabilities{}
}
func (s *StationDB) UpdateNeighbor(mac MAC, n RSSINeighbor, age time.Duration) {
	if s.entries[mac] != nil {
		s.neighbors.Update(mac, n, age)
	}
}
func (s *StationDB) Neighbors(mac MAC, now time.Time, age time.Duration) []RSSINeighbor {
	s.Tick(now)
	return s.neighbors.Get(mac, now, age)
}
