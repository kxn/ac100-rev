package admin

import (
	"context"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/mobility"
)

func TestPMKRoamCallbacksKeepSameServiceAndExpireDifferentService(t *testing.T) {
	m, _ := testController(t)
	m.config.Services = []Service{{ID: "office", Enabled: true}, {ID: "guest", Enabled: true}}
	m.assignments = WLANAssignments{"a": {"office": {1: 1}}, "b": {"office": {2: 3}, "guest": {2: 4}}}
	now := time.Now()
	m.known = map[string]cweng.APStatus{"a": {ID: "a", Online: true, ConnectedAt: now}, "b": {ID: "b", Online: true, ConnectedAt: now}}
	m.pmks = mobility.PMKCache{}
	m.pmks.Start(now)
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: "a", RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
	m.handlePMK("a", now, false, capwap.PrivStaPMKReq{Operation: 0, Radio: 1, WLAN: 1, MAC: mac, PMKR0: [32]byte{1}})
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: "b", RadioID: 2, WLANID: 3, Kind: "associate", Seen: now.Add(time.Second)})
	if key, result := m.pmks.Lookup(mobility.MAC(mac), "office", now.Add(240*time.Second)); result != 0 || key.Key[0] != 1 {
		t.Fatal("same-service roam lost its original PMK after a sweep", result)
	}
	// A service change on this AP must arm the old service's deletion too.
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: "b", RadioID: 2, WLANID: 4, Kind: "associate", Seen: now.Add(241 * time.Second)})
	if _, result := m.pmks.Lookup(mobility.MAC(mac), "office", now.Add(360*time.Second)); result != 1 {
		t.Fatal("different-service roam retained the old PMK indefinitely", result)
	}
}

func TestPMKLocationDisableDoesNotWaitForACKAndArmsExpiry(t *testing.T) {
	for _, kind := range []string{"radio", "wlan"} {
		t.Run(kind, func(t *testing.T) {
			m, e := testController(t)
			f, ap := newDeferredAP(t, e)
			now := time.Now()
			service := Service{ID: "office", SSID: "Office", Security: "open", Enabled: true, Radios: []uint8{1}}
			cfg := Config{Services: []Service{service}}
			m.config = cfg
			m.known[ap.ID] = ap
			slot, err := m.allocate(ap.ID, service.ID, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			mac := [6]byte{2, 1, 2, 3, 4, 5}
			m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: ap.ConnectedAt, RadioID: 1, WLANID: uint32(slot), Kind: "associate", Seen: now})
			m.handlePMK(ap.ID, ap.ConnectedAt, false, capwap.PrivStaPMKReq{Operation: 0, Radio: 1, WLAN: slot, MAC: mac, PMKR0: [32]byte{1}})
			seen, left, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			oldCallback := m.clients.OnTransition
			m.clients.OnTransition = func(ev cweng.ClientTransition) {
				oldCallback(ev)
				if ev.Kind == "disconnected" {
					close(left)
				}
			}
			f.mu.Lock()
			f.onCommand = func(p *capwap.ParsedPacket) {
				for _, el := range p.Elements {
					if kind == "radio" && el.Type == 0x1f || kind == "wlan" && el.Type == 0x403 {
						close(seen)
						<-release // no ACK until the leave callback has run
					}
				}
			}
			f.mu.Unlock()
			ctx, cancel := context.WithTimeout(cweng.PinAP(context.Background(), ap), time.Second)
			defer cancel()
			completed := make(chan error, 1)
			go func() {
				if kind == "radio" {
					off := false
					m.reconcileRadio(ctx, ap, RadioSetting{Radio: 1, Enabled: &off}, cfg.Version)
					completed <- nil
				} else {
					service.Enabled = false
					completed <- m.apply(ctx, ap, service, cfg)
				}
			}()
			select {
			case <-seen:
			case <-ctx.Done():
				close(release)
				t.Fatal("disable was not sent")
			}
			select {
			case <-left:
			case <-ctx.Done():
				close(release)
				t.Fatal("leave callback waited for AP ACK")
			}
			if n, _ := m.clients.RadioCount(ap.ID, 1); n != 0 {
				close(release)
				t.Fatal("station survived disable", n)
			}
			close(release)
			if err := <-completed; err != nil {
				t.Fatal(err)
			}
			if _, code := m.pmks.Lookup(mobility.MAC(mac), "office", now.Add(120*time.Second)); code != 1 {
				t.Fatal("disable did not arm PMK deletion", code)
			}
		})
	}
}

func TestPMKIdleReportingCapabilityExcludesRoleFive(t *testing.T) {
	for _, roleFive := range []bool{false, true} {
		m, _ := testController(t)
		now := time.Now()
		ap := cweng.APStatus{ID: "a", Online: true, State: "RUN", ConnectedAt: now, MultiLink: 1, MultiLinkSet: true, GeneralCapabilities: []uint32{1}, Encapsulated: roleFive, ProductType: 1}
		m.observeAPState(ap)
		mac := [6]byte{2, 1, 2, 3, 4, 5}
		m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: now, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
		m.clients.Tick(now.Add(1200 * time.Second))
		rows := m.clients.All()
		if len(rows) != 1 {
			t.Fatal("missing station fixture", roleFive, rows)
		}
		if got := rows[0].State; (got == "disconnected") == roleFive {
			t.Fatal("capability0/role5 idle gate", roleFive, got)
		}
	}
}

func TestPMKFailedDisableSubmissionKeepsAssociation(t *testing.T) {
	m, _ := testController(t)
	now := time.Now()
	ap := cweng.APStatus{ID: "offline", ConnectedAt: now}
	m.clients.APState(ap.ID, now, true, now, true)
	m.clients.StationEvent(cweng.ClientEvent{MAC: [6]byte{2, 1}, APID: ap.ID, Connection: now, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
	if err := m.requestLocationDisable(context.Background(), ap, 7, radioElements(RadioSetting{Radio: 1}), 1, 0); err == nil {
		t.Fatal("offline queue submission succeeded")
	}
	if count, _ := m.clients.RadioCount(ap.ID, 1); count != 1 {
		t.Fatal("failed submission released station", count)
	}
}

func TestPMKRadioReinitClearsCandidateReadinessUntilFreshReport(t *testing.T) {
	m, _, target, mac, _ := rssiRoamingFixture(t)
	bssid := [6]byte{2, 10, 1}
	report := capwap.PrivApStatistics{Radios: []capwap.APRadioStatistics{{Radio: 2, Bandwidth: 3}}, VAPs: []capwap.APVAPStatistics{{Radio: 2, WLAN: 1, BSSID: bssid}}}
	m.observeAPStatistics(target.ID, target.ConnectedAt, report)
	if _, ok := m.candidateLocked(mac, m.known[target.ID], 2, 1, bssid, -50, true); !ok {
		t.Fatal("candidate fixture is not ready")
	}
	m.observeLocationDisabled(target, 2, 0, time.Now())
	if _, ok := m.candidateLocked(mac, m.known[target.ID], 2, 1, bssid, -50, true); ok {
		t.Fatal("radio reinit retained stale candidate")
	}
	m.observeAPStatistics(target.ID, target.ConnectedAt, report)
	if _, ok := m.candidateLocked(mac, m.known[target.ID], 2, 1, bssid, -50, true); !ok {
		t.Fatal("fresh report did not restore candidate")
	}
}
