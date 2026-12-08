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

func TestReauditV4BSTMUnknownRate(t *testing.T) {
	m, source, target, mac, now := v4RoamingFixture(t)
	target.ProductType = 2
	m.known[target.ID] = target
	got := m.calculateRoamingLocked(source, capwap.PrivRoamingTrigger{Radio: 1, Stations: []capwap.RoamTriggerStation{{MAC: mac, WLAN: 1, RSSI: -90, Neighbors: []capwap.RoamNeighborReport{{BSSID: [6]byte{2, 10, 5}, RCPI: 120}}}}}, now)
	if len(got) != 0 {
		t.Fatalf("V4 original skips BSTM rate -1, Go selected role7: %+v", got)
	}
}
func TestReauditV4StationOrder(t *testing.T) {
	m, source, target, mac, now := v4RoamingFixture(t)
	other := [6]byte{2, 9, 8, 7, 6, 5}
	m.clients.StationEvent(cweng.ClientEvent{MAC: other, APID: source.ID, Connection: source.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
	m.stationStatistics.UpdateNeighbor(mobility.MAC(other), mobility.RSSINeighbor{AP: target.ID, Radio: 2, WLAN: 1, RSSI: -50, At: now}, mobility.NeighborAge(30))
	got := m.calculateRoamingLocked(source, capwap.PrivRoamingTrigger{Radio: 1, Stations: []capwap.RoamTriggerStation{
		{MAC: mac, WLAN: 1, RSSI: -90, Neighbors: []capwap.RoamNeighborReport{{BSSID: [6]byte{2, 10, 5}, RCPI: 120}}},
		{MAC: other, WLAN: 1, RSSI: -90}}}, now)
	if len(got) != 1 || len(got[0].Stations) != 2 {
		t.Fatalf("invalid fixture %+v", got)
	}
	if got[0].Stations[0].MAC != other {
		t.Fatalf("V4 original list_move puts non-BSTM first; Go kept BSTM first: %x", got[0].Stations[0].MAC)
	}
}
func TestReauditChannelBySSIDUsesAssignedSlot(t *testing.T) {
	m, _, ap, _, _ := v4RoamingFixture(t)
	ap.GeneralCapabilities = []uint32{1 << 25}
	ap.SubCapabilities = map[uint16]uint32{25: 1}
	m.config.Services[0].WLAN = 9
	_, els := workingChannelElements(ap, m.config, capwap.PrivApWorkingChannelList{}, m.assignments, serviceWorkingChannels([]cweng.APStatus{ap}, m.config, m.assignments))
	found := false
	for _, el := range els {
		if len(el.Value) > 15 && binary.BigEndian.Uint16(el.Value[6:]) == 0xc0 && el.Value[10] == 2 {
			found = true
			if got, want := el.Value[15], m.assignments[ap.ID]["office"][2]; got != want {
				t.Fatalf("0xc0 targets logical WLAN %d; AP radio actually assigned slot %d", got, want)
			}
		}
	}
	if !found {
		t.Fatal("missing0xc0")
	}
}

func TestMasterClaimGatesRuntimeConfigurationAndActiveAPCount(t *testing.T) {
	m, e := testController(t)
	e.RegisterObservationHandlers()
	f, ap := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		p.Elements = append(p.Elements, capwap.Element{Type: 0x32, Value: []byte{0, 0, 8, 16}})
	})
	if !ap.Online || ap.ConfigurationActive() || e.ActiveAPCount() != 0 {
		t.Fatal("standby counted as active", ap)
	}
	cfg := Config{Services: []Service{{ID: "office", SSID: "Office", Security: "open", Enabled: true, Radios: []uint8{1}}}}
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	f.mu.Lock()
	commands := f.commands
	f.mu.Unlock()
	if commands != 0 {
		t.Fatal("runtime configuration sent before master claim")
	}
	req, _ := capwap.NewParsedPacket(9)
	req.Control.SeqNum = 5
	req.Elements = []capwap.Element{privateSetting(0x40, []byte{0, 0, 0, 1}), privateSetting(0x41, make([]byte, 16))}
	if _, err := f.conn.Write(req.Assemble()); err != nil {
		t.Fatal(err)
	}
	select {
	case rsp := <-f.responses:
		if rsp.Control.MsgType != 10 {
			t.Fatal(rsp)
		}
	case <-ctx.Done():
		t.Fatal("master report received no response")
	}
	fresh := e.APs()[0]
	fresh.Capabilities = ap.Capabilities
	fresh.Radios = ap.Radios
	if !fresh.ConfigurationActive() || e.ActiveAPCount() != 1 {
		t.Fatal("master callback did not activate AP")
	}
	m.reconcileAP(ctx, fresh, cfg)
	expireChecksumTimers(t, m)
	f.mu.Lock()
	ssid := f.active[[2]byte{1, 1}]
	f.mu.Unlock()
	if ssid != "Office" {
		t.Fatal("master callback did not enable runtime configuration", ssid)
	}
}
