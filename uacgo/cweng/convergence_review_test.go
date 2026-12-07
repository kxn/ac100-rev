package cweng

import (
	"testing"
	"time"
	"uacgo/capwap"
)

func TestConvergenceStationStatisticsMatchRadioWLANWithoutMovingAP(t *testing.T) {
	for _, tc := range []struct {
		name           string
		radio, wlan    uint8
		stale, offline bool
		want           bool
	}{
		{name: "same_slots_other_AP", radio: 1, wlan: 1, want: true},
		{name: "other_radio", radio: 2, wlan: 1},
		{name: "other_wlan", radio: 1, wlan: 2},
		{name: "stale_reporter_connection", radio: 1, wlan: 1, stale: true},
		{name: "disconnected_station", radio: 1, wlan: 1, offline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, s, _ := requestTestSession(t)
			table := NewClientTable()
			e.RegisterWstaHandlers(table)
			start := time.Now().Add(-time.Second)
			current := "current-ap"
			table.APState(current, start, true, start, true)
			connection := s.Created
			if tc.stale {
				connection = connection.Add(time.Second)
			}
			table.APState(sessionID(s), connection, true, start, true)
			mac := [6]byte{2, 1, 2, 3, 4, 5}
			signal := int8(-40)
			ev := ClientEvent{MAC: mac, APID: current, Connection: start, RadioID: 1, WLANID: 1, RSSI: &signal, Kind: "associate", Seen: start}
			table.StationEvent(ev)
			if tc.offline {
				ev.Kind, ev.Seen = "disassociate", start.Add(time.Millisecond)
				table.StationEvent(ev)
			}
			p := capwap.PrivStaStatisticsReq{Count: 1, Records: []capwap.StaStatisticsRecord{{MAC: mac, Radio: tc.radio, WLAN: tc.wlan, RSSI: -60, NegotiatedMbps: 866}}}
			req, _ := capwap.NewParsedPacket(9)
			req.Control.SeqNum = 1
			req.Elements = []capwap.Element{vendorElement(0x52, p.AssembleValue())}
			e.handleSessionPacket(s, req, req.Assemble())
			got := table.All()[0]
			if got.APID != current || got.Connection != start || (got.State == "disconnected") != tc.offline {
				t.Fatal("statistics changed association ownership", got)
			}
			if tc.want {
				if got.Statistics == nil || got.Statistics.NegotiatedMbps != 866 || got.RSSI == nil || *got.RSSI != -60 || !got.idleAt.After(start) {
					t.Fatal("original52 matching branch was not consumed", got)
				}
			} else if got.Statistics != nil || got.RSSI == nil || *got.RSSI != -40 || !got.idleAt.Equal(start) {
				t.Fatal("rejected report changed statistics or idle clock", got)
			}
		})
	}
}
