package cweng

import (
	"testing"
	"time"
	"uacgo/capwap"
)

func TestStationIdleTimerUsesRSSIClockAndFirmwareBoundaries(t *testing.T) {
	start := time.Unix(20000, 0)
	for _, tc := range []struct {
		name      string
		reporting bool
		age       int
		refresh   string
		signal    int8
		expired   bool
	}{
		{"boundary904", true, 904, "", 0, false},
		{"boundary905", true, 905, "", 0, true},
		{"legacy_without_reports", false, 1200, "", 0, false},
		{"ip_does_not_keep_alive", true, 1200, "ip", 0, true},
		{"invalid_zero_rssi", true, 1200, "rssi", 0, true},
		{"invalid_weak_rssi", true, 1200, "rssi", -96, true},
		{"valid_minus95", true, 1200, "rssi", -95, false},
		{"valid_minus1", true, 1200, "rssi", -1, false},
		{"statistics_refresh", true, 1200, "statistics", -50, false},
		{"invalid_statistics", true, 1200, "statistics", -128, true},
		{"association_keeps_original_idle_clock", true, 1200, "associate", -50, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := NewClientTable()
			table.nextIdleSweep = start.Add(300 * time.Second)
			table.APState("a", start, true, start, tc.reporting)
			mac := [6]byte{2, 1, 2, 3, 4, 5}
			table.StationEvent(ClientEvent{MAC: mac, APID: "a", Connection: start, RadioID: 1, WLANID: 1, Kind: "associate", Seen: start})
			if tc.refresh != "" {
				table.StationEvent(ClientEvent{MAC: mac, APID: "a", Connection: start, RadioID: 1, WLANID: 1, Kind: tc.refresh, Seen: start.Add(1000 * time.Second), RSSI: &tc.signal, IP: "192.0.2.1"})
			}
			var left []ClientTransition
			table.OnTransition = func(e ClientTransition) { left = append(left, e) }
			// Crossing the age threshold alone cannot replace the 300s timer.
			table.Tick(start.Add(299 * time.Second))
			table.Tick(start.Add(time.Duration(tc.age) * time.Second))
			got := table.All()[0]
			if (got.State == "disconnected") != tc.expired {
				t.Fatalf("state=%s age=%d refresh=%s", got.State, tc.age, tc.refresh)
			}
			if tc.expired && (len(left) != 1 || left[0].Kind != "disconnected") {
				t.Fatal("missing leave callback", left)
			}
		})
	}
}

func TestStationDisableLocationScopesEpochRadioWLANAndMLO(t *testing.T) {
	start := time.Unix(20000, 0)
	table := NewClientTable()
	table.APState("a", start, true, start, true)
	table.APState("b", start, true, start, true)
	for i := byte(1); i <= 4; i++ {
		ap, radio, wlan := "a", uint8(1), uint32(1)
		if i == 2 {
			wlan = 2
		}
		if i == 3 {
			radio = 2
		}
		if i == 4 {
			ap = "b"
		}
		table.StationEvent(ClientEvent{MAC: [6]byte{2, 0, 0, 0, 0, i}, APID: ap, Connection: start, RadioID: radio, WLANID: wlan, Kind: "associate", Seen: start})
	}
	table.DisableLocation("a", start.Add(-time.Second), 1, 0, start.Add(time.Second))
	if n, _ := table.RadioCount("a", 1); n != 2 {
		t.Fatal("old epoch removed stations", n)
	}
	table.DisableLocation("a", start, 1, 1, start.Add(time.Second))
	if n, _ := table.RadioCount("a", 1); n != 1 {
		t.Fatal("WLAN scope", n)
	}
	table.DisableLocation("a", start, 1, 0, start.Add(2*time.Second))
	for _, row := range table.All() {
		if row.State == "disconnected" && (row.APID != "a" || row.RadioID != 1) {
			t.Fatal("released another radio/AP", row)
		}
	}
	root, a, b := [6]byte{2, 1, 0, 0, 0, 1}, [6]byte{2, 1, 0, 0, 0, 2}, [6]byte{2, 1, 0, 0, 0, 3}
	table.StationEvent(ClientEvent{MAC: root, MLD: &root, MLOLinks: []capwap.AssociationLink{{MAC: a, Radio: 1, WLAN: 1}, {MAC: b, Radio: 2, WLAN: 2}}, APID: "a", Connection: start, RadioID: 1, WLANID: 1, Kind: "associate", Seen: start.Add(3 * time.Second)})
	table.DisableLocation("a", start, 2, 2, start.Add(4*time.Second))
	for _, row := range table.All() {
		if row.MLD != nil && row.State != "disconnected" {
			t.Fatal("MLO peer survived", row)
		}
	}
}

func TestStationMLOMissingReportKeepsDBLivenessWithoutSignalSample(t *testing.T) {
	now := time.Now()
	start := now.Add(-1200 * time.Second)
	table := NewClientTable()
	table.nextIdleSweep = start.Add(300 * time.Second)
	table.APState("a", start, true, start, true)
	root, a, b := [6]byte{2, 1, 0, 0, 0, 1}, [6]byte{2, 1, 0, 0, 0, 2}, [6]byte{2, 1, 0, 0, 0, 3}
	table.StationEvent(ClientEvent{MAC: root, MLD: &root, MLOLinks: []capwap.AssociationLink{{MAC: a, Radio: 1, WLAN: 1, RSSI: -50}, {MAC: b, Radio: 2, WLAN: 1, RSSI: -60}}, APID: "a", Connection: start, RadioID: 1, WLANID: 1, Kind: "associate", Seen: start})
	rssi := int8(-50)
	table.StationEvent(ClientEvent{MAC: a, APID: "a", Connection: start, RadioID: 1, WLANID: 1, Kind: "statistics", RSSI: &rssi, Seen: now})
	table.MLOStatisticsMissing("a", start, []capwap.StaStatisticsRecord{{MAC: a, Radio: 1, WLAN: 1}})
	table.Tick(now)
	for _, row := range table.All() {
		if row.State != "connected" {
			t.Fatal("missing-report sentinel failed to keep group alive", row)
		}
		if row.MAC == b && (!row.RSSIAt.Equal(start) || row.RSSI == nil || *row.RSSI != -60 || row.DisplayRSSI == nil || *row.DisplayRSSI != -95) {
			t.Fatal("sentinel became a fresh measured RSSI", row)
		}
	}
}
