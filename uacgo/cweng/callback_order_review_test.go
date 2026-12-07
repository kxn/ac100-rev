package cweng

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
)

// Expected traces are captured by audit_callback_dispatch.py from original
// registration -> original linked-list insertion -> original dispatch.
func TestCallbackOrderMatchesOriginalRegistrationAndDispatch(t *testing.T) {
	b, err := os.ReadFile("../testdata/v4-callback-dispatch.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []struct {
			Priorities []uint16 `json:"priorities"`
			Entity     bool     `json:"entity"`
			Failure    bool     `json:"callbacks_return_failure"`
			Indices    []int    `json:"callback_indices"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Vectors) != 32 {
		t.Fatal("incomplete original traces")
	}
	for _, v := range fixture.Vectors {
		r := newRegistry()
		var called []int
		for i, priority := range v.Priorities {
			i := i
			callback := func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool {
				called = append(called, i)
				return !v.Failure
			}
			if v.Entity {
				r.RegisterEnt(1, priority, "source-trace", callback)
			} else {
				r.Register(9, priority, "source-trace", callback)
			}
		}
		if v.Entity {
			r.fireEnt(1, &Ctx{})
		} else {
			r.handleMsg(&Ctx{}, 9, &capwap.ParsedPacket{}, &capwap.ParsedPacket{})
		}
		if !reflect.DeepEqual(called, v.Indices) {
			t.Fatalf("priorities=%v entity=%v failure=%v got=%v original=%v", v.Priorities, v.Entity, v.Failure, called, v.Indices)
		}
	}
}

func TestCallbackOrderCompoundAssociationRoamingAndStatistics(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.RadioCount = 1
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	var trace []string
	table.OnTransition = func(ev ClientTransition) { trace = append(trace, "association") }
	e.OnRoamingTrigger = func(string, time.Time, capwap.PrivRoamingTrigger) {
		trace = append(trace, "roaming")
		rows := table.All()
		if len(rows) != 1 || rows[0].State != "connected" || rows[0].Statistics != nil {
			t.Fatal("trigger must see same-packet association, but only previous-packet statistics", rows)
		}
	}
	e.OnStationStatistics = func(string, time.Time, capwap.StaStatisticsRecord) {
		trace = append(trace, "statistics")
		rows := table.All()
		if len(rows) != 1 || rows[0].Statistics == nil || rows[0].Statistics.NegotiatedMbps != 866 {
			t.Fatal("statistics lost newly associated station", rows)
		}
	}
	stats := capwap.PrivStaStatisticsReq{Count: 1, Records: []capwap.StaStatisticsRecord{{MAC: mac, Radio: 1, WLAN: 1, RSSI: -60, NegotiatedMbps: 866}}}
	trigger := capwap.PrivRoamingTrigger{Radio: 1}
	// Wire order is deliberately statistics -> trigger -> association. The
	// registry, rather than element position, determines the policy timeline.
	association := (capwap.LegacyAssociation{Radio: 1, WLAN: 1, MAC: mac}).AssembleValue()
	req, _ := capwap.NewParsedPacket(9)
	req.Control.SeqNum = 1
	req.Elements = []capwap.Element{vendorElement(0x52, stats.AssembleValue()), vendorElement(0x58, trigger.AssembleValue()), vendorElement(2, association)}
	e.handleSessionPacket(s, req, req.Assemble())
	if !reflect.DeepEqual(trace, []string{"association", "roaming", "statistics"}) {
		t.Fatal("compound packet differs from original100->90->80", trace)
	}
}

func TestCallbackOrderBuiltinTiesUseOriginalInitialization(t *testing.T) {
	for _, observationsFirst := range []bool{false, true} {
		e, s, _ := requestTestSession(t)
		s.apEntry.RadioCount = 1
		s.apEntry.Capabilities = []RadioCapability{{RadioID: 1, MaxPower: 30}}
		table := NewClientTable()
		if observationsFirst {
			e.RegisterObservationHandlers()
			e.RegisterWstaHandlers(table)
		} else {
			e.RegisterWstaHandlers(table)
			e.RegisterObservationHandlers()
		}
		var trace []string
		e.OnRadioObservation = func(string, time.Time, RadioStatus) { trace = append(trace, "driver") }
		e.OnRoamingTrigger = func(string, time.Time, capwap.PrivRoamingTrigger) {
			trace = append(trace, "roaming")
			if s.radioStatus[1].Channel != 11 {
				t.Fatal("trigger consumed pre-callback radio channel")
			}
		}
		e.OnChannelScan = func(string, time.Time, []capwap.ChannelScanSample) { trace = append(trace, "acs") }
		req, _ := capwap.NewParsedPacket(9)
		rsp, _ := capwap.NewParsedPacket(10)
		req.Elements = []capwap.Element{
			vendorElement(0x58, (capwap.PrivRoamingTrigger{Radio: 1}).AssembleValue()),
			vendorElement(0x9c, []byte{1, 6, 1, 20, 0, 0, 0, 0, 0, 0}),
			vendorElement(0x25, []byte{1, 1, 11, 0, 20}),
		}
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
		if !reflect.DeepEqual(trace, []string{"driver", "roaming", "acs"}) {
			t.Fatal("equal-priority callbacks differ from original main -> RD -> roam49/58/9c", observationsFirst, trace)
		}
		var names []string
		for _, reg := range e.reg.msgs[9] {
			if reg.prio == 100 {
				names = append(names, reg.name)
			}
		}
		if !reflect.DeepEqual(names, []string{"multi_link_request", "uac_wsta_wtp_event"}) {
			t.Fatal("master/standby must be visible to same-packet association", names)
		}
	}
}

func TestCallbackOrderRepeatedReassociationDoesNotConsumeFutureStatistics(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.RadioCount = 1
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	ready, triggers := false, 0
	table.OnTransition = func(ClientTransition) { ready = false }
	e.OnStationStatistics = func(string, time.Time, capwap.StaStatisticsRecord) { ready = true }
	e.OnRoamingTrigger = func(string, time.Time, capwap.PrivRoamingTrigger) {
		triggers++
		if ready || len(table.All()) != 1 || table.All()[0].State != "connected" {
			t.Fatal("reassociation callback and trigger lost original ordering", triggers, ready, table.All())
		}
	}
	stats := capwap.PrivStaStatisticsReq{Count: 1, Records: []capwap.StaStatisticsRecord{{MAC: mac, Radio: 1, WLAN: 1}}}
	for cycle := 0; cycle < 2048; cycle++ {
		for step := 0; step < 2; step++ {
			req, _ := capwap.NewParsedPacket(9)
			req.Control.SeqNum = byte(cycle*2 + step + 1)
			if step == 0 {
				req.Elements = []capwap.Element{vendorElement(2, (capwap.LegacyAssociation{Radio: 1, WLAN: 1, MAC: mac}).AssembleValue()), vendorElement(0x52, stats.AssembleValue()), vendorElement(0x58, (capwap.PrivRoamingTrigger{Radio: 1}).AssembleValue())}
			} else {
				req.Elements = []capwap.Element{vendorElement(3, append([]byte{1, 1}, mac[:]...))}
			}
			e.handleSessionPacket(s, req, req.Assemble())
			select {
			case <-sent:
			default:
				t.Fatal("missing event response", cycle, step)
			}
			if step == 0 && !ready {
				t.Fatal("statistics did not recover after trigger", cycle)
			}
		}
	}
	if triggers != 2048 || table.All()[0].State != "disconnected" {
		t.Fatal("repeated sequence wrap or leave stopped dispatch", triggers, table.All())
	}
}

func TestCallbackOrderJoinTransportParametersPrecedeAllListeners(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.RegisterAttachHandlers(fixtureIdentity{})
	called := false
	e.Register(3, 65535, "first-extension", func(ctx *Ctx, _, _ *capwap.ParsedPacket) bool {
		called = true
		if ctx.Session.RetransInterval != 9000 || ctx.Session.RetransMax != 7 || ctx.Session.RetransMode != 1 || !ctx.Session.retransmitReported {
			t.Fatal("Join transport preprocessing ran after a business callback")
		}
		return true
	})
	req, _ := capwap.NewParsedPacket(3)
	rsp, _ := capwap.NewParsedPacket(4)
	req.Elements = []capwap.Element{vendorElement(0x86, (capwap.PrivRetransmit{Interval: 9, MaxRetries: 7, Mode: 1}).AssembleValue())}
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	if !called {
		t.Fatal("no Join listener executed")
	}
}

func TestCallbackOrderMasterSwitchPrecedesSamePacketAssociation(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.RadioCount = 1
	s.apEntry.GeneralCapabilities[0] = 1 << 4
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	e.RegisterObservationHandlers()
	e.OnAPState = func(ap APStatus) { table.APState(ap.ID, ap.ConnectedAt, ap.ConfigurationActive(), time.Now()) }
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	for index, link := range []uint32{1, 0, 1} {
		e.CheckAssociation = func(string, uint8, uint8, [6]byte, *int8, *capwap.AssociationMLO) uint32 {
			if s.multiLink != link {
				t.Fatal("association used old master/standby state", link, s.multiLink)
			}
			return 0
		}
		req, _ := capwap.NewParsedPacket(9)
		req.Control.SeqNum = byte(index + 1)
		req.Elements = []capwap.Element{vendorElement(2, (capwap.LegacyAssociation{Radio: 1, WLAN: 1, MAC: mac}).AssembleValue()), vendorElement(0x40, capwap.AppendUint32BE(nil, link))}
		e.handleSessionPacket(s, req, req.Assemble())
		select {
		case <-sent:
		default:
			t.Fatal("missing switch response")
		}
		rows := table.All()
		if len(rows) != 1 || (rows[0].State == "connected") != (link == 1) {
			t.Fatal("same-packet association escaped new standby state", link, rows)
		}
	}
}
