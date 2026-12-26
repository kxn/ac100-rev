package admin

import (
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func rrmPair(t *testing.T) (*Manager, *cweng.Engine, *deferredAP, cweng.APStatus, cweng.APStatus) {
	t.Helper()
	m, e := testController(t)
	m.mu.Lock()
	if m.config.Mobility == nil {
		p := defaultMobility()
		m.config.Mobility = &p
	}
	m.config.Mobility.ModeSource, m.config.Mobility.NetworkMode, m.config.Mobility.CurrentMode = v4ModeSource, 2, 2
	m.mu.Unlock()
	f, a := newDeferredAP(t, e)
	_, b := newDeferredAP(t, e)
	for _, ap := range []*cweng.APStatus{&a, &b} {
		ap.GeneralCapabilities = []uint32{1 << 27}
		ap.MAC = ap.ID
		ap.Capabilities = []cweng.RadioCapability{{RadioID: 1, Band: "2.4 GHz", Channels: []int{1, 6, 11}, Modes: []int{6}, Bandwidths: []int{0}, MinPower: 3, MaxPower: 24, DefaultPower: 24, MaxClients: 64}}
		ap.RadioStatus = []cweng.RadioStatus{{Radio: 1, Channel: 1, Power: 24}}
	}
	am, _ := parseMAC6(a.ID)
	bm, _ := parseMAC6(b.ID)
	a.RRMReports = []cweng.RRMReport{{Radio: 1, ReceivedAt: time.Now(), Neighbors: []capwap.RrmNeigh{{MAC: bm, Samples: []capwap.RrmRSSI{{Radio: 1, Power: 24, RSSI: -45}}}}}}
	b.RRMReports = []cweng.RRMReport{{Radio: 1, ReceivedAt: time.Now(), Neighbors: []capwap.RrmNeigh{{MAC: am, Samples: []capwap.RrmRSSI{{Radio: 1, Power: 24, RSSI: -45}}}}}}
	m.mu.Lock()
	m.known = map[string]cweng.APStatus{a.ID: a, b.ID: b}
	m.mu.Unlock()
	return m, e, f, a, b
}
func TestRRMMeasuredGraphSeparatesChannelsAndBoundsPower(t *testing.T) {
	_, _, _, a, b := rrmPair(t)
	r := rrmTestRule()
	r.ID = "r"
	r.Name = "Rule"
	r.Frequency = 1
	plan, err := planRRM(r, []cweng.APStatus{b, a}, Config{}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 2 || plan[0].Channel == plan[1].Channel || plan[0].Power != 24 || plan[1].Power != 24 {
		t.Fatal(plan)
	}
	if _, err = planRRM(r, []cweng.APStatus{a, b}, Config{}, time.Now().Add(time.Minute)); err != nil {
		t.Fatal("timeout permits a graph without reports", err)
	}
}
func settleRRMTargets(m *Manager) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ap := range m.known {
		m.settled[ap.ID] = configurationKey(effectiveRadioConfig(m.config, ap), ap.ConnectedAt)
	}
}
func TestRRMCandidateOrderComesFromAPMutexDomain(t *testing.T) {
	c := cweng.RadioCapability{Band: "5 GHz", Channels: []int{36, 149, 165}, MutexChannels: "149 36"}
	got := rrmAllowed(c, RRMBand{Bandwidth: 5, Channels: []int{36, 149, 165}})
	if len(got) != 2 || got[0] != 149 || got[1] != 36 {
		t.Fatal(got)
	}
}
func rrmTestRule() RRMRule {
	r := defaultRRMRule()
	r.Enabled, r.Channel, r.Power = true, true, true
	r.Band2G.MinPower, r.Band2G.MaxPower = 3, 24
	r.Band5G.MinPower, r.Band5G.MaxPower, r.Band5G.Bandwidth = 3, 24, 3
	r.Band5G.Channels = []int{36, 40, 44, 48}
	return r
}

func TestDefaultRRMRuleUsesFourChannels(t *testing.T) {
	r := defaultRRMRule()
	if len(r.Band2G.Channels) == 0 || len(r.Band2G.Channels) > 4 || len(r.Band5G.Channels) == 0 || len(r.Band5G.Channels) > 4 {
		t.Fatalf("default RRM rule = %+v", r)
	}
}
