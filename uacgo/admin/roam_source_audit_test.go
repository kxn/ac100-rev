package admin

import (
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestRadioAutoWidthUsesWLANFallback(t *testing.T) {
	m, _ := testController(t)
	for _, band := range []string{"2.4 GHz", "5 GHz"} {
		ap := cweng.APStatus{ID: "a", Capabilities: []cweng.RadioCapability{{RadioID: 1, Band: band, TxStreams: 2}}}
		b := radioBand(ap, 1)
		for _, tc := range []struct {
			width uint16
			want  uint8
		}{{0, 0}, {1, 1}, {2, 0}, {3, 2}, {5, 3}, {6, 0}} {
			want := tc.want
			if band == "5 GHz" && (tc.width == 2 || tc.width == 6) {
				want = 2
			}
			got := m.radioPHYLocked(ap, cweng.RadioStatistics{APRadioStatistics: capwap.APRadioStatistics{Radio: 1, Bandwidth: tc.width}}, b)
			if got.Bandwidth != want {
				t.Fatalf("%s auto observed width %d: got %d want %d", band, tc.width, got.Bandwidth, want)
			}
		}
	}
}

func TestRoamingMeshRateUsesRoleAndCurrentParent(t *testing.T) {
	m, _ := testController(t)
	target := cweng.APStatus{ID: "02:00:00:00:00:02", Online: true, MeshDevice: true, MeshParent: "02:00:00:00:00:01", Capabilities: []cweng.RadioCapability{{RadioID: 1, Band: "5 GHz", TxStreams: 2}}, RadioStatistics: []cweng.RadioStatistics{{APRadioStatistics: capwap.APRadioStatistics{Radio: 1, Bandwidth: 3}}}}
	mac, bssid := [6]byte{2, 1, 2, 3, 4, 5}, [6]byte{2, 2, 2, 3, 4, 5}
	// 4eb314 requires Mesh DB rate for roles4/6/8. Missing is rate0,
	// rather than silently treating the RE as an ordinary wired AP.
	n, ok := m.candidateLocked(mac, target, 1, 1, bssid, -60, true)
	if !ok || n.Rate != 0 {
		t.Fatal("missing Mesh rate became full WLAN rate", n, ok)
	}
	plain := target
	plain.MeshParent = ""
	base, ok := m.candidateLocked(mac, plain, 1, 1, bssid, -60, true)
	if !ok || base.Rate <= 100 {
		t.Fatal("fixture has no usable WLAN rate", base, ok)
	}
	m.known[target.MeshParent] = cweng.APStatus{ID: target.MeshParent, Mesh: &cweng.MeshReport{Nodes: []cweng.MeshNode{{MAC: target.ID, Rate: 100, Wireless: false}}}}
	m.known["old-parent"] = cweng.APStatus{ID: "old-parent", Mesh: &cweng.MeshReport{Nodes: []cweng.MeshNode{{MAC: target.ID, Rate: 4000, Wireless: true}}}}
	n, ok = m.candidateLocked(mac, target, 1, 1, bssid, -60, true)
	if !ok || n.Rate != base.Rate*100/(base.Rate+100) {
		t.Fatal("Mesh rate used link flag or stale parent", n, base)
	}
	for _, kind := range []uint8{1, 2, 3, 4} {
		ap := plain
		ap.ProductType = kind
		ap.Encapsulated = kind == 1
		// A role5 AP reaches the estimator only after its CAP master callback.
		ap.MultiLink, ap.MultiLinkSet = 1, true
		n, ok := m.candidateLocked(mac, ap, 1, 1, bssid, -60, true)
		if !ok || (n.Rate != -1) != (kind == 3) {
			t.Fatal("role gate differs from 4eb314", kind, n, ok)
		}
	}
}

func TestPMKFailureDeletesStationOnItsCurrentAP(t *testing.T) {
	m, e := testController(t)
	e.RegisterWstaHandlers(m.clients)
	oldAP, a := newDeferredAP(t, e)
	requestingAP, b := newDeferredAP(t, e)
	m.known[a.ID], m.known[b.ID] = a, b
	mac := [6]byte{2, 3, 4, 5, 6, 7}
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: a.ID, Connection: a.ConnectedAt, RadioID: 2, WLANID: 1, State: "connected", Kind: "associate", Seen: time.Now()})
	request := capwap.PrivStaPMKReq{Operation: 1, Radio: 1, WLAN: 1, MAC: mac}
	p, _ := capwap.NewParsedPacket(9)
	p.Control.SeqNum = 44
	p.Elements = []capwap.Element{privateSetting(0x49, request.AssembleValue())}
	if _, err := requestingAP.conn.Write(p.Assemble()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		oldAP.mu.Lock()
		found := false
		for _, packet := range oldAP.packets {
			if packet.Control.MsgType != 25 {
				continue
			}
			for _, el := range packet.Elements {
				if el.Type == 0x12 {
					v, err := capwap.ParseDeleteStation(el.Value)
					if err != nil || v.RadioID != 2 || string(v.MAC) != string(mac[:]) {
						oldAP.mu.Unlock()
						t.Fatal("wrong station release", v, err)
					}
					found = true
				}
			}
		}
		oldAP.mu.Unlock()
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("PMK failure did not send Delete Station to current AP")
		}
		time.Sleep(time.Millisecond)
	}
	requestingAP.mu.Lock()
	for _, packet := range requestingAP.packets {
		if packet.Control.MsgType == 25 {
			requestingAP.mu.Unlock()
			t.Fatal("deleted station on requesting AP")
		}
	}
	requestingAP.mu.Unlock()
	for _, c := range m.clients.All() {
		if c.MAC == mac && c.State != "disconnected" {
			t.Fatal("PMK failure kept station connected")
		}
	}
}
