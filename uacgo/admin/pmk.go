package admin

import (
	"context"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/mobility"
)

func (m *Manager) observePMKTransition(ev cweng.ClientTransition) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observePMKTransitionLocked(ev)
}

func (m *Manager) observePMKTransitionLocked(ev cweng.ClientTransition) {
	if m.pmkTransitions == nil {
		m.pmkTransitions = map[[6]byte]uint64{}
	}
	if ev.Sequence <= m.pmkTransitions[ev.MAC] {
		return
	}
	m.pmkTransitions[ev.MAC] = ev.Sequence
	fields := []any{"client", eventMAC(ev.MAC), "transition", ev.Kind, "ap_id", ev.AP, "service_id", ev.ServiceID, "at", ev.At, "sequence", ev.Sequence,
		"source", ev.Source, "session", ev.Session, "radio", ev.Radio, "wlan", ev.WLAN, "ssid", ev.SSID,
		"from_ap", ev.FromAP, "from_radio", ev.FromRadio, "previous_wlan", ev.PreviousWLAN, "previous_session", ev.PreviousSession,
		"rssi_dbm", ev.RSSI, "rssi_at", ev.RSSIAt, "previous_rssi_dbm", ev.PreviousRSSI, "previous_rssi_at", ev.PreviousRSSIAt,
		"ip", ev.IP, "connected_at", ev.ConnectedAt, "previous_connected_at", ev.PreviousConnectedAt}
	if !ev.PreviousConnectedAt.IsZero() && !ev.At.Before(ev.PreviousConnectedAt) {
		fields = append(fields, "previous_association_ms", ev.At.Sub(ev.PreviousConnectedAt).Milliseconds())
	}
	m.event("client.transition", fields...)
	if ev.Kind == "disconnected" {
		m.pmks.Disconnect(mobility.MAC(ev.MAC), ev.At)
		m.stationStatistics.Disconnect(mobility.MAC(ev.MAC), ev.At)
	} else {
		// wsta_db_sta_assoc@63c5e0 emits old-location event1 before new
		// event0. Same-service association cancels its expiry; moving to a
		// different service must leave the old PMK scheduled for deletion.
		if ev.Kind == "roamed" || ev.Kind == "service_changed" {
			m.pmks.Disconnect(mobility.MAC(ev.MAC), ev.At)
			m.stationStatistics.Disconnect(mobility.MAC(ev.MAC), ev.At)
		}
		// The firmware resolves uac_wservice_get_wserv_id at the callback.
		// UI ServiceID may be blank while a commit is settling or after an
		// unrelated config revision; neither means this slot changed service.
		service := ""
		if ev.WLAN > 0 && ev.WLAN <= 255 {
			if s := m.serviceForSlotLocked(ev.AP, ev.Radio, uint8(ev.WLAN)); s != nil {
				service = s.ID
			}
		}
		m.pmks.Associate(mobility.MAC(ev.MAC), service, ev.AP, ev.At)
		m.automaticStationAssociatedLocked(ev.AP, ev.At)
		m.stationStatistics.AssociateLocation(mobility.MAC(ev.MAC), ev.AP, m.known[ev.AP].ConnectedAt, ev.Radio, uint8(ev.WLAN), ev.At)
	}
}

func (m *Manager) handlePMK(ap string, connection time.Time, special bool, request capwap.PrivStaPMKReq) *capwap.PrivStaPMKReq {
	if request.Operation == 3 && !special {
		return nil
	}
	if request.Operation != 0 && request.Operation != 1 && request.Operation != 3 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if known, ok := m.known[ap]; ok && known.ConnectedAt.After(connection) {
		return nil
	}
	service := ""
	if s := m.serviceForSlotLocked(ap, request.Radio, request.WLAN); s != nil {
		service = s.ID
	}
	mac := mobility.MAC(request.MAC)
	now := time.Now()
	m.event("pmk.request", "ap_id", ap, "session", connection, "client", eventMAC(mac), "operation", request.Operation, "special", special, "radio", request.Radio, "wlan", request.WLAN, "service_id", service)
	if request.Operation == 0 {
		if service == "" {
			return nil
		}
		m.pmks.Inform(mac, mobility.PMK{Service: service, AP: ap, Key: request.PMKR0, Name: request.PMKR0Name}, now)
		return nil
	}
	key, result := m.pmks.Lookup(mac, service, now)
	m.event("pmk.lookup", "ap_id", ap, "client", eventMAC(mac), "service_id", service, "result", result, "special", special)
	request.Operation, request.Result = 2, result
	if result == 0 {
		request.PMKR0, request.PMKR0Name = key.Key, key.Name
	}
	return &request
}

// PMK failure follows 4e46c0 -> 766fdc -> 754c74 -> 75efec: release
// the station's current DB location and queue msg25/Delete Station there.
// The requesting AP can be a different AP; never substitute its location.
func (m *Manager) queueStationRelease(station cweng.ClientEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ap, ok := m.known[station.APID]
	if !ok || !ap.Online || station.RadioID == 0 || station.Seen.Before(ap.ConnectedAt) || (!station.Connection.IsZero() && !station.Connection.Equal(ap.ConnectedAt)) {
		return
	}
	m.event("pmk.release", "ap_id", station.APID, "client", eventMAC(station.MAC), "radio", station.RadioID, "session", ap.ConnectedAt)
	value := (capwap.DeleteStation{RadioID: station.RadioID, MAC: station.MAC[:]}).AssembleValue()
	ticket, err := m.engine.QueueAP(context.Background(), ap, 25, []capwap.Element{{Type: 0x12, Value: value}})
	finish := func(err error) {
		state := ApplyStatus{AP: ap.ID, Service: "pmk-release", State: "acknowledged", At: time.Now()}
		if err != nil {
			state.State, state.Error = "failed", err.Error()
		}
		if current, ok := m.known[ap.ID]; ok && current.ConnectedAt.Equal(ap.ConnectedAt) {
			m.status[ap.ID+"/pmk-release"] = state
		}
	}
	if err != nil {
		finish(err)
		return
	}
	go func() {
		_, err := ticket.Wait(context.Background())
		m.mu.Lock()
		defer m.mu.Unlock()
		finish(err)
	}()
}
