package cweng

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/internal/eventlog"
)

func TestStationDiagnosticsRetainIgnoredLeaveWithoutBackfill(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	e.Events, err = eventlog.Open(path, 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Events.Close()
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	a := newSession(&net.UDPAddr{}, e.acData)
	b := newSession(&net.UDPAddr{}, e.acData)
	a.apEntry = &APEntry{MAC: "02:00:00:00:00:01", RadioCount: 2}
	b.apEntry = &APEntry{MAC: "02:00:00:00:00:02", RadioCount: 2}
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	secret := []byte("opaque-backfill-do-not-log")
	run := func(s *Session, seq uint8, kind uint16, value []byte) {
		req, _ := capwap.NewParsedPacket(9)
		req.Control.SeqNum = seq
		req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, kind, []capwap.PrivElementValue{{Type: kind, Value: value}})}}
		rsp, _ := capwap.NewParsedPacket(10)
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	}
	assoc := capwap.LegacyAssociation{Radio: 2, WLAN: 1, MAC: mac, Backfill: secret}
	run(a, 41, 2, assoc.AssembleValue())
	run(b, 42, 2, assoc.AssembleValue())
	run(a, 43, 3, (capwap.StaDeassoc{Radio: 2, WlanID: 1, MAC: mac}).AssembleValue())
	run(a, 44, 3, []byte{2, 1})
	if rows := table.All(); len(rows) != 1 || rows[0].APID != sessionID(b) || rows[0].State != "connected" {
		t.Fatal("diagnostics changed stale-leave semantics", rows)
	}
	e.Events.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, secret) {
		t.Fatal("opaque backfill leaked")
	}
	var reports, malformed int
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var r map[string]any
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		if r["event"] == "client.station_parse_error" {
			malformed++
		}
		if r["event"] != "client.station_report" {
			continue
		}
		reports++
		if r["packet_sequence"] == float64(43) && (r["reason_present"] != false || r["matches_current_location"] != false || r["previous_ap"] != sessionID(b)) {
			t.Fatal("lost old-AP leave evidence", r)
		}
	}
	if reports != 3 || malformed != 1 {
		t.Fatal("missing diagnostic records", reports, malformed)
	}
}

func TestTransitionDiagnosticFactsAreCapturedBeforeCallback(t *testing.T) {
	table := NewClientTable()
	now := time.Now()
	rssi := int8(-72)
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	table.StationEvent(ClientEvent{Kind: "associate", MAC: mac, APID: "old", Connection: now.Add(-time.Hour), RadioID: 2, WLANID: 3, RSSI: &rssi, Seen: now})
	table.StationEvent(ClientEvent{Kind: "associate", MAC: mac, APID: "new", Connection: now.Add(-time.Minute), RadioID: 1, WLANID: 2, Seen: now.Add(time.Second)})
	rssi = -20
	tr := table.Transitions(0)[1]
	if tr.FromAP != "old" || tr.PreviousWLAN != 3 || tr.PreviousRSSI == nil || *tr.PreviousRSSI != -72 || !tr.PreviousRSSIAt.Equal(now) || !tr.PreviousSession.Equal(now.Add(-time.Hour)) || !tr.PreviousConnectedAt.Equal(now) || !tr.Session.Equal(now.Add(-time.Minute)) {
		t.Fatal("transition facts changed or lost sample age", tr)
	}
}
