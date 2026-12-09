package cweng

import "time"

type ClientTransition struct {
	Session             time.Time `json:"session,omitempty"`
	RSSI                *int8     `json:"rssi_dbm,omitempty"`
	RSSIAt              time.Time `json:"rssi_at,omitempty"`
	IP                  string    `json:"ip,omitempty"`
	ConnectedAt         time.Time `json:"connected_at,omitempty"`
	PreviousConnectedAt time.Time `json:"previous_connected_at,omitempty"`
	PreviousSession     time.Time `json:"previous_session,omitempty"`
	PreviousRSSI        *int8     `json:"previous_rssi_dbm,omitempty"`
	PreviousRSSIAt      time.Time `json:"previous_rssi_at,omitempty"`
	PreviousWLAN        uint32    `json:"previous_wlan,omitempty"`
	VLAN                *uint16   `json:"vlan_id,omitempty"`
	SSID                string    `json:"ssid,omitempty"`
	ServiceID           string    `json:"service_id,omitempty"`
	Sequence            uint64    `json:"sequence"`
	At                  time.Time `json:"at"`
	MAC                 [6]byte   `json:"mac"`
	Kind                string    `json:"kind"`
	AP                  string    `json:"ap_id"`
	Radio               uint8     `json:"radio_id"`
	WLAN                uint32    `json:"wlan_id"`
	FromAP              string    `json:"from_ap,omitempty"`
	FromRadio           uint8     `json:"from_radio,omitempty"`
	Source              string    `json:"source"`
}

func (t *ClientTable) unlockAndNotify(after uint64, beforeNotify ...func()) {
	_, notify := t.unlockAndDeferNotify(after, beforeNotify...)
	notify()
}

// A native AP event can mutate the station DB while the caller owns its
// configuration lock. Return notifications so they run after that lock is
// released; the DB deletion itself is synchronous.
func (t *ClientTable) unlockAndDeferNotify(after uint64, beforeNotify ...func()) ([]ClientTransition, func()) {
	callback := t.OnTransition
	implicit := t.OnImplicitLeave
	var pending []ClientTransition
	{
		for i := len(t.transitions) - 1; i >= 0 && t.transitions[i].Sequence > after; i-- {
			v := t.transitions[i]
			if v.VLAN != nil {
				n := *v.VLAN
				v.VLAN = &n
			}
			pending = append(pending, v)
		}
	}
	t.mu.Unlock()
	for i, j := 0, len(pending)-1; i < j; i, j = i+1, j-1 {
		pending[i], pending[j] = pending[j], pending[i]
	}
	return pending, func() {
		for _, f := range beforeNotify {
			f()
		}
		for _, event := range pending {
			if callback != nil {
				callback(event)
			}
			if implicit != nil && event.Kind == "roamed" && event.FromAP != "" && (event.FromAP != event.AP || event.FromRadio != event.Radio) {
				implicit(event)
			}
		}
	}
}

// AP manager event6 calls free_all_sta_in_ap with a nil delete callback.
// Release the DB rows (including MLO peers), without sending Delete Station
// or changing the AP's online epoch. Caller invokes notify after its locks.
func (t *ClientTable) DisableAPDeferred(ap string, connection time.Time, at time.Time) ([]ClientTransition, func()) {
	t.mu.Lock()
	after := t.transitionSeq
	if epoch, ok := t.epochs[ap]; !ok || epoch.Connection.Equal(connection) {
		for _, old := range t.m {
			if old.State != "connected" || old.APID != ap || !old.Connection.IsZero() && !old.Connection.Equal(connection) {
				continue
			}
			if old.MLD != nil {
				t.disconnectMLOLocked(old, at, "led_wifi_changed")
			} else {
				next := old
				next.State, next.Kind, next.Seen = "disconnected", "led_wifi_changed", at
				t.m[old.MAC] = next
				t.recordTransition(old, true, next)
			}
		}
	}
	return t.unlockAndDeferNotify(after)
}

func (t *ClientTable) recordTransition(old ClientEvent, known bool, next ClientEvent) {
	kind := ""
	if next.State == "connected" && (!known || old.State != "connected") {
		kind = "connected"
	}
	if known && old.State == "connected" && next.State == "disconnected" {
		kind = "disconnected"
	}
	if known && old.State == "connected" && next.State == "connected" && clientPosition(old) != clientPosition(next) {
		kind = "roamed"
	}
	if kind == "" && known && old.State == "connected" && next.State == "connected" && !sameClientService(old, next) {
		kind = "service_changed"
	}
	if kind == "" {
		return
	}
	t.transitionSeq++
	v := ClientTransition{VLAN: next.VLAN, SSID: next.SSID, ServiceID: next.ServiceID, Sequence: t.transitionSeq, At: next.Seen, MAC: next.MAC, Kind: kind, AP: next.APID, Radio: next.RadioID, WLAN: next.WLANID, Source: next.Kind}
	// Copy diagnostic facts at the transition, rather than looking up a newer
	// station/AP state in an asynchronous callback. Signals retain sample times.
	v.Session, v.RSSIAt, v.IP, v.ConnectedAt = next.Connection, next.RSSIAt, next.IP, next.ConnectedAt
	if next.RSSI != nil {
		n := *next.RSSI
		v.RSSI = &n
	}
	if known {
		v.PreviousConnectedAt, v.PreviousSession, v.PreviousWLAN = old.ConnectedAt, old.Connection, old.WLANID
		v.PreviousRSSIAt = old.RSSIAt
		if old.RSSI != nil {
			n := *old.RSSI
			v.PreviousRSSI = &n
		}
	}
	if kind == "roamed" {
		v.FromAP = old.APID
		v.FromRadio = old.RadioID
	}
	t.transitions = append(t.transitions, v)
	if len(t.transitions) > 10000 {
		t.transitions = append([]ClientTransition{}, t.transitions[len(t.transitions)-10000:]...)
	}
}
func (t *ClientTable) Transitions(after uint64) []ClientTransition {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []ClientTransition{}
	for _, v := range t.transitions {
		if v.Sequence > after {
			if v.VLAN != nil {
				vlan := *v.VLAN
				v.VLAN = &vlan
			}
			out = append(out, v)
		}
	}
	return out
}

// Successful operation3 uses the old DB RSSI, or zero if no station exists
// (4e46c0), then calls association directly without an admission check.
func (t *ClientTable) AssociatePMK(event ClientEvent) {
	rssi := int8(0)
	t.mu.Lock()
	if old, ok := t.m[event.MAC]; ok && old.RSSI != nil {
		rssi = *old.RSSI
	}
	t.mu.Unlock()
	event.RSSI = &rssi
	t.StationEvent(event)
}

// uac_wstation_free_sta_by_mac on a failed PMK lookup releases the currently
// associated location, which can be different from the requesting AP.
func (t *ClientTable) DisconnectStation(mac [6]byte, at time.Time) {
	t.mu.Lock()
	old, ok := t.m[mac]
	if !ok || old.State != "connected" {
		t.mu.Unlock()
		return
	}
	after := t.transitionSeq
	if old.MLD != nil {
		t.disconnectMLOLocked(old, at, "pmk_lookup_failed")
	} else {
		next := old
		next.State, next.Seen, next.Kind = "disconnected", at, "pmk_lookup_failed"
		t.m[mac] = next
		t.recordTransition(old, true, next)
	}
	t.unlockAndNotify(after, func() {
		if t.OnRelease != nil {
			t.OnRelease(old)
		}
	})
}

// AP lifecycle releases the old epoch's DB membership. The separate idle
// timer only ages RSSI-reporting stations. Late old teardowns cannot
// delete one another's station records.
func (t *ClientTable) APState(ap string, connection time.Time, online bool, at time.Time, rssiReporting ...bool) {
	t.apState(ap, connection, online, at, 0, rssiReporting...)
}

// APStateRevision orders callbacks within the same connection (e.g.
// master/standby), after the caller releases its own configuration mutex.
func (t *ClientTable) APStateRevision(ap string, connection time.Time, online bool, at time.Time, rssiReporting bool, revision uint64) {
	t.apState(ap, connection, online, at, revision, rssiReporting)
}
func (t *ClientTable) apState(ap string, connection time.Time, online bool, at time.Time, revision uint64, rssiReporting ...bool) {
	t.mu.Lock()
	after := t.transitionSeq
	if t.epochs == nil {
		t.epochs = map[string]clientEpoch{}
	}
	if epoch := t.epochs[ap]; epoch.Connection.After(connection) || epoch.Connection.Equal(connection) && revision != 0 && revision < epoch.Revision {
		t.mu.Unlock()
		return
	}
	if prior := t.epochs[ap]; revision == 0 && prior.Connection.Equal(connection) {
		revision = prior.Revision
	}
	reports := false
	if len(rssiReporting) > 0 {
		reports = rssiReporting[0]
	} else if prior, ok := t.epochs[ap]; ok && prior.Connection.Equal(connection) {
		reports = prior.RSSIReporting
	}
	t.epochs[ap] = clientEpoch{Connection: connection, Online: online, RSSIReporting: reports, Revision: revision}
	for mac, old := range t.m {
		if old.APID != ap || old.State != "connected" {
			continue
		}
		if online {
			if old.Connection == connection || old.Connection.IsZero() && !old.Seen.Before(connection) {
				continue
			}
		} else if !old.Connection.IsZero() && old.Connection != connection {
			continue
		}
		next := old
		next.State = "disconnected"
		next.Kind = "ap_offline"
		next.Seen = at
		t.m[mac] = next
		t.recordTransition(old, true, next)
	}
	t.unlockAndNotify(after)
}

type clientEpoch struct {
	Connection    time.Time
	Online        bool
	RSSIReporting bool
	Revision      uint64
}

// Tick mirrors _wsta_idle_timer_handle@63e1dc: a 300s timer, only rows
// marked by capability0 at association (role5 excluded), age strictly >904s.
// IP/device/native membership facts cannot refresh the RSSI idle clock.
func (t *ClientTable) Tick(now time.Time) {
	t.mu.Lock()
	after := t.transitionSeq
	defer t.unlockAndNotify(after)
	if t.nextIdleSweep.IsZero() {
		t.nextIdleSweep = now.Add(300 * time.Second)
		return
	}
	if now.Before(t.nextIdleSweep) {
		return
	}
	t.nextIdleSweep = now.Add(300 * time.Second)
	for _, old := range t.m {
		if old.State != "connected" || !old.idleReporting || old.idleAt.IsZero() || now.Unix()-old.idleAt.Unix() <= 904 {
			continue
		}
		if old.MLD != nil {
			t.disconnectMLOLocked(old, now, "rssi_idle")
		} else {
			next := old
			next.State, next.Kind, next.Seen = "disconnected", "rssi_idle", now
			t.m[old.MAC] = next
			t.recordTransition(old, true, next)
		}
	}
}

// DisableLocation is _uac_wsta_rd_disable@632a98 / wlan_disable@632904.
// WLAN zero selects the entire radio. These are DB leave callbacks, not
// station-delete requests; the radio/WLAN command itself removes the AP VAP.
func (t *ClientTable) DisableLocation(ap string, connection time.Time, radio, wlan uint8, at time.Time) {
	t.mu.Lock()
	after := t.transitionSeq
	defer t.unlockAndNotify(after)
	if epoch, ok := t.epochs[ap]; ok && !epoch.Connection.Equal(connection) {
		return
	}
	for _, old := range t.m {
		if old.State != "connected" || old.APID != ap || old.RadioID != radio || wlan != 0 && old.WLANID != uint32(wlan) || !old.Connection.IsZero() && !old.Connection.Equal(connection) || old.Seen.After(at) {
			continue
		}
		if old.MLD != nil {
			t.disconnectMLOLocked(old, at, "location_disabled")
		} else {
			next := old
			next.State, next.Kind, next.Seen = "disconnected", "location_disabled", at
			t.m[old.MAC] = next
			t.recordTransition(old, true, next)
		}
	}
}
