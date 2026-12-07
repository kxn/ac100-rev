package mobility

import (
	"testing"
	"time"
)

func TestGoScopedLocationResetIncludesRetainedStatistics(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ap          string
		radio, wlan uint8
		stale       bool
		want        bool
	}{
		{name: "AP", ap: "a", want: true},
		{name: "radio", ap: "a", radio: 1, want: true},
		{name: "WLAN", ap: "a", radio: 1, wlan: 1, want: true},
		{name: "other_AP", ap: "b"},
		{name: "other_radio", ap: "a", radio: 2},
		{name: "other_WLAN", ap: "a", radio: 1, wlan: 2},
		{name: "old_connection", ap: "a", radio: 1, wlan: 1, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var db StationDB
			start := time.Unix(20000, 0)
			mac := MAC{2, 1}
			db.AssociateLocation(mac, "a", start, 1, 1, start)
			db.Observe(mac, 1, 0x942, 5)
			db.Disconnect(mac, start)
			connection := start
			if tc.stale {
				connection = start.Add(-time.Second)
			}
			db.DisconnectLocation(tc.ap, connection, tc.radio, tc.wlan, start.Add(100*time.Second))
			db.Tick(start.Add(910 * time.Second))
			if (db.entries[mac] != nil) != tc.want {
				t.Fatal("retained row did not follow Go location reset scope")
			}
			if tc.want {
				e := db.entries[mac]
				if !e.DeleteAt.Equal(start.Add(1005*time.Second)) || e.StatisticsReady || e.Capabilities.Word[1] != 0x942 {
					t.Fatal("reset revived readiness or lost retained PHY", e)
				}
				db.Tick(start.Add(1010 * time.Second))
				if db.entries[mac] != nil {
					t.Fatal("extended retention never expired")
				}
			}
		})
	}
}
