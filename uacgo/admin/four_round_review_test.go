package admin

import (
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/mobility"
)

func TestFourRoundOneRoamWaitsForFreshStationStatistics(t *testing.T) {
	m, _, target, mac, now := rssiRoamingFixture(t)
	m.stationStatistics.Observe(mobility.MAC(mac), 1, 0x942, 5)
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: target.ID, Connection: target.ConnectedAt, RadioID: 2, WLANID: 1, Kind: "associate", Seen: now.Add(time.Second)})
	if got := m.stationStatistics.Capabilities(mobility.MAC(mac)); got.Ready[1] {
		t.Fatal("old-location event1 did not invalidate statistics", got)
	}
	m.observeStationStatistics(target.ID, target.ConnectedAt, capwap.StaStatisticsRecord{MAC: mac, Radio: 2, WLAN: 1, SupportWord: 0x711, Bandwidth: 0})
	if got := m.stationStatistics.Capabilities(mobility.MAC(mac)); !got.Ready[1] || got.Word[1] != 0x942 {
		t.Fatal("new52 did not activate retained PHY maxima", got)
	}
}

// Advance the lifecycle clock for 48 hours without sleeping or contacting an
// AP. Each cycle traverses the real ClientTable -> Manager association/leave
// callbacks, statistics readiness, same-service PMK retention and V4 selector.
func TestFourRoundFourLongRunRoamingLifecycle(t *testing.T) {
	m, source, target, mac, start := v4RoamingFixture(t)
	source.Capabilities = target.Capabilities
	source.RadioStatistics = append([]cweng.RadioStatistics(nil), target.RadioStatistics...)
	m.known[source.ID] = source
	m.observeAPStatistics(source.ID, source.ConnectedAt, capwap.PrivApStatistics{VAPs: []capwap.APVAPStatistics{{Radio: 2, WLAN: 1, BSSID: [6]byte{2, 10, 6}}}})
	current, next := source, target
	m.pmks.Inform(mobility.MAC(mac), mobility.PMK{Service: "office", AP: source.ID}, start)
	for step := 1; step <= 48*60*2; step++ {
		now := start.Add(time.Duration(step) * 30 * time.Second)
		m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: next.ID, Connection: next.ConnectedAt, RadioID: 2, WLANID: 1, Kind: "associate", Seen: now})
		current, next = next, current
		m.balance.Tick(now)
		m.pmks.Tick(now)
		m.stationStatistics.Tick(now)
		if m.stationStatistics.Capabilities(mobility.MAC(mac)).Ready[1] {
			t.Fatal("move reused previous station statistics", step)
		}
		if _, code := m.pmks.Lookup(mobility.MAC(mac), "office", now); code != 0 {
			t.Fatal("same-service roaming lost PMK after minute sweeps", step, code)
		}
		m.observeStationStatistics(current.ID, current.ConnectedAt, capwap.StaStatisticsRecord{MAC: mac, Radio: 2, WLAN: 1, SupportWord: 0x942, Bandwidth: 5})
		if !m.stationStatistics.Capabilities(mobility.MAC(mac)).Ready[1] {
			t.Fatal("fresh52 failed to reactivate estimator", step)
		}
		m.stationStatistics.UpdateNeighbor(mobility.MAC(mac), mobility.RSSINeighbor{AP: next.ID, Radio: 2, WLAN: 1, RSSI: -50, At: now}, 45*time.Second)
		report := capwap.PrivRoamingTrigger{Radio: 2, Stations: []capwap.RoamTriggerStation{{MAC: mac, WLAN: 1, RSSI: -90}}}
		results := m.calculateRoamingLocked(m.known[current.ID], report, now)
		if len(results) != 1 || len(results[0].Stations) != 1 || len(results[0].Stations[0].Candidates) != 1 {
			t.Fatal("long-run selector stopped producing a candidate", step, results)
		}
		row := results[0].Stations[0]
		if results[0].APs[row.Candidates[0].APIndex] != apMAC(next) || row.APBitmap[0]&3 != 3 {
			t.Fatal("candidate/recipient bitmap diverged", step, results)
		}
	}
	// An offline station must eventually lose both retained statistics and PMK.
	end := start.Add(48*time.Hour + time.Second)
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: current.ID, Connection: current.ConnectedAt, RadioID: 2, WLANID: 1, Kind: "disassociate", Seen: end})
	m.pmks.Tick(end.Add(906 * time.Second))
	m.stationStatistics.Tick(end.Add(906 * time.Second))
	if _, code := m.pmks.Lookup(mobility.MAC(mac), "office", end.Add(906*time.Second)); code != 1 {
		t.Fatal("offline PMK retained indefinitely")
	}
	if rows := m.stationStatistics.Neighbors(mobility.MAC(mac), end.Add(906*time.Second), time.Hour); len(rows) != 0 {
		t.Fatal("offline statistics and neighbor allocation survived sweep", rows)
	}
}
