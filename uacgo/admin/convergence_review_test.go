package admin

import (
	"context"
	"encoding/binary"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/mobility"
)

func TestConvergenceDelayedPolicyCannotRestoreOldWorkingChannels(t *testing.T) {
	for _, perService := range []bool{false, true} {
		t.Run(map[bool]string{false: "global66", true: "per_service_c0"}[perService], func(t *testing.T) {
			m, e := testController(t)
			f, ap := newDeferredAP(t, e)
			ap.GeneralCapabilities = []uint32{1 << 25}
			if perService {
				ap.SubCapabilities = map[uint16]uint32{25: 1}
			}
			oldChannel, newChannel := 6, 11
			previous := Config{Version: 1, Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &oldChannel}}, Services: []Service{{ID: "office", Enabled: true, Radios: RadioList{1}}}}
			current := previous
			current.Version = 2
			current.Radios = []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &newChannel}}
			m.mu.Lock()
			m.config = current
			m.known[ap.ID] = ap
			m.assignments = WLANAssignments{ap.ID: {"office": {1: 1}}}
			m.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			m.syncWorkingChannels(ctx)
			// The old producer resumes after the new callback's notification.
			// Only the working set is asserted: other policy inputs are equal.
			m.applyMobility(ctx, ap, previous)
			if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			n := 0
			for _, packet := range f.packets {
				for _, el := range packet.Elements {
					if el.Type != 0x25 {
						continue
					}
					typ := uint16(0x66)
					if perService {
						typ = 0xc0
					}
					value, ok := privateEnvelopeValue(el.Value, typ)
					if !ok {
						continue
					}
					if perService {
						value = value[12:]
					}
					if len(value) != 24 || binary.BigEndian.Uint32(value) != 1<<newChannel {
						t.Fatal("old worker restored an obsolete channel set", value)
					}
					n++
				}
			}
			// The original roam master callback explicitly repeats the current
			// bitmap after statistics control, even if RD already notified it.
			if n != 2 {
				t.Fatal("expected background notification plus one current master copy", n)
			}
		})
	}
}

func TestConvergenceWorkingChannelsHonorCurrentSchedule(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{1 << 25}
	ap.SubCapabilities = map[uint16]uint32{25: 1}
	channel := 11
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.config = Config{Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &channel}}, Services: []Service{
		{ID: "scheduled_off", Enabled: true, Radios: RadioList{1}, Options: &WirelessOptions{Schedule: &ServiceSchedule{Enabled: true, Timezone: "UTC", Action: "off", Windows: []WeeklyWindow{{Days: 127, Start: 0, End: 1440}}}}},
		{ID: "always_on", Enabled: true, Radios: RadioList{1}},
	}}
	m.assignments = WLANAssignments{ap.ID: {"scheduled_off": {1: 1}, "always_on": {1: 2}}}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.queueWorkingChannels(ctx, ap)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	found := false
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if value, ok := privateEnvelopeValue(el.Value, 0xc0); el.Type == 0x25 && ok {
				if len(value) != 36 || value[5] != 2 {
					t.Fatal("current schedule was ignored by working-channel notification", value)
				}
				found = true
			}
		}
	}
	if !found {
		t.Fatal("enabled service lost its channel notification")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.config.Services[0].Enabled {
		t.Fatal("schedule evaluation mutated persisted enabled state")
	}
}

func TestConvergenceStationStatisticsUseOriginalSenderAndSlotGate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		radio, wlan uint8
		stale       bool
		want        bool
	}{
		{name: "same_slots_other_AP", radio: 1, wlan: 1, want: true},
		{name: "other_radio", radio: 2, wlan: 1},
		{name: "other_wlan", radio: 1, wlan: 2},
		{name: "stale_sender", radio: 1, wlan: 1, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, source, target, mac, now := rssiRoamingFixture(t)
			source.Capabilities = target.Capabilities
			m.known[source.ID] = source
			m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: target.ID, Connection: target.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now.Add(time.Millisecond)})
			connection := source.ConnectedAt
			if tc.stale {
				source.ConnectedAt = source.ConnectedAt.Add(time.Second)
				m.known[source.ID] = source
			}
			m.observeStationStatistics(source.ID, connection, capwap.StaStatisticsRecord{MAC: mac, Radio: tc.radio, WLAN: tc.wlan, SupportWord: 0x731, Bandwidth: 1})
			got := m.stationStatistics.Capabilities(mobility.MAC(mac))
			if got.Ready[0] != tc.want {
				t.Fatal("Go PHY readiness differs from original report gate", got)
			}
			if c := m.clients.All()[0]; c.APID != target.ID || c.Connection != target.ConnectedAt {
				t.Fatal("statistics moved current association", c)
			}
		})
	}
}

func TestGoScopedDisableResetsStatisticsAfterStationAlreadyLeft(t *testing.T) {
	m, source, _, mac, now := rssiRoamingFixture(t)
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: source.ID, Connection: source.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "disassociate", Seen: now})
	// No connected ClientTable row remains for DisableLocation to release.
	// Go's separate scoped statistics reset still normalizes retention;
	// the V4 async-wrapper pointer defect is a disclosed difference.
	m.observeLocationDisabled(source, 1, 1, now.Add(100*time.Second))
	if n := m.stationStatistics.ActiveStationsOnAP(source.ID, now.Add(910*time.Second)); n != 1 {
		t.Fatal("inactive statistics row was omitted by WLAN callback", n)
	}
	if n := m.stationStatistics.ActiveStationsOnAP(source.ID, now.Add(1010*time.Second)); n != 0 {
		t.Fatal("extended statistics retention did not expire", n)
	}
}

func TestGoScopedRetainedStatisticsAPLeaveRequiresCurrentNotification(t *testing.T) {
	for _, kind := range []string{"offline", "standby", "stale_offline"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := testController(t)
			start := time.Now().Add(-200 * time.Second)
			ap := cweng.APStatus{ID: "a", ConnectedAt: start, Online: true, State: "RUN", GeneralCapabilities: []uint32{1 << 4}, MultiLink: 1, MultiLinkSet: true}
			m.observeAPState(ap)
			mac := [6]byte{2, 1}
			ev := cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: start, RadioID: 1, WLANID: 1, Kind: "associate", Seen: start}
			m.clients.StationEvent(ev)
			ev.Kind, ev.Seen = "disassociate", start.Add(time.Second)
			m.clients.StationEvent(ev)
			switch kind {
			case "offline":
				ap.Online, ap.State = false, "OFFLINE"
				m.observeAPState(ap)
			case "standby":
				ap.MultiLink = 0
				m.observeAPState(ap)
			case "stale_offline":
				oldRevision := m.apStateRevisions[ap.ID]
				m.observeAPState(ap)
				ap.Online, ap.State = false, "OFFLINE"
				m.notifyClientAPState(ap, oldRevision)
			}
			n := m.stationStatistics.ActiveStationsOnAP(ap.ID, start.Add(910*time.Second))
			if (n == 1) != (kind == "offline") {
				t.Fatal("AP Leave/standby/revision scopes diverged", kind, n)
			}
		})
	}
}

func TestConvergenceWeeklongRoamingWithLateReportsAndRadioReinit(t *testing.T) {
	m, a, b, mac, start := v4RoamingFixture(t)
	a.Capabilities = b.Capabilities
	a.RadioStatistics = append([]cweng.RadioStatistics(nil), b.RadioStatistics...)
	m.known[a.ID] = a
	current, other := a, b
	m.pmks.Inform(mobility.MAC(mac), mobility.PMK{Service: "office", AP: a.ID}, start)
	for step := 1; step <= 7*24*30; step++ {
		now := start.Add(time.Duration(step) * 2 * time.Minute)
		current, other = other, current
		m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: current.ID, Connection: current.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
		if step%12 == 0 {
			m.observeLocationDisabled(current, 1, 0, now.Add(10*time.Millisecond))
			m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: current.ID, Connection: current.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now.Add(20 * time.Millisecond)})
		}
		if m.stationStatistics.Capabilities(mobility.MAC(mac)).Ready[0] {
			t.Fatal("association/reinit reused current statistics", step)
		}
		// A delayed52 from the former AP takes the original MAC/slot path.
		rssi := int8(-60)
		m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: other.ID, Connection: other.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "statistics", RSSI: &rssi, Seen: now.Add(time.Second)})
		m.observeStationStatistics(other.ID, other.ConnectedAt, capwap.StaStatisticsRecord{MAC: mac, Radio: 1, WLAN: 1, SupportWord: 0x731, Bandwidth: 1})
		if got := m.clients.All()[0]; got.APID != current.ID || got.RSSI == nil || *got.RSSI != -60 || got.State != "connected" {
			t.Fatal("late report changed ownership or failed to refresh RSSI", step, got)
		}
		if !m.stationStatistics.Capabilities(mobility.MAC(mac)).Ready[0] {
			t.Fatal("late report never restored original ready path", step)
		}
		for i, ap := range []cweng.APStatus{a, b} {
			m.observeAPStatistics(ap.ID, ap.ConnectedAt, capwap.PrivApStatistics{Radios: []capwap.APRadioStatistics{{Radio: 1, Channel: 6}}, VAPs: []capwap.APVAPStatistics{{Radio: 1, WLAN: 1, BSSID: [6]byte{2, 20, byte(i + 1)}}}})
		}
		m.balance.Tick(now)
		m.pmks.Tick(now)
		m.stationStatistics.Tick(now)
		if _, result := m.pmks.Lookup(mobility.MAC(mac), "office", now); result != 0 {
			t.Fatal("same-service PMK expired during long operation", step, result)
		}
		m.stationStatistics.UpdateNeighbor(mobility.MAC(mac), mobility.RSSINeighbor{AP: other.ID, Radio: 1, WLAN: 1, RSSI: -50, At: now}, 45*time.Second)
		results := m.calculateRoamingLocked(m.known[current.ID], capwap.PrivRoamingTrigger{Radio: 1, Stations: []capwap.RoamTriggerStation{{MAC: mac, WLAN: 1, RSSI: -90}}}, now)
		if len(results) != 1 || len(results[0].Stations[0].Candidates) != 1 {
			t.Fatal("candidate stopped after timer/report/reinit interaction", step, results)
		}
	}
}
