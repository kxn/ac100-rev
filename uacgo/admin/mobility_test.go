package admin

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestRoamControlWireAndPolicyReferenceValidation(t *testing.T) {
	p := defaultMobility()
	if err := p.validate(Config{}); err != nil {
		t.Fatal(err)
	}
	r := p.Default
	r.R = true
	r.Band2G.RSSIKick = true
	// Independent field sequence from V6 @0x4e8a94, signed RSSI on the wire.
	want := []byte{1, 1, 1, 1, 181, 1, 176, 20, 0, 10, 1, 176, 0, 171, 20, 0, 10, 1, 8, 2, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if got := r.wire(0); !bytes.Equal(got, want) {
		t.Fatalf("roam control %x", got)
	}
	p.Balance = []BalanceRule{{ID: "bad", Name: "Bad", Clients: 20, Difference: 4, MaxFailures: 10, RSSI: -75, PolicyTarget: PolicyTarget{Groups: []string{"missing"}}}}
	if p.validate(Config{}) == nil {
		t.Fatal("missing group accepted")
	}
}
func TestBalanceUsesDiscoveredPeerAndBoundedRejections(t *testing.T) {
	m, _ := testController(t)
	s := Service{ID: "office", SSID: "Office", Security: "open", Enabled: true, Radios: []uint8{1}}
	p := defaultMobility()
	p.Balance = []BalanceRule{{ID: "rule", Name: "Rule", Enabled: true, Clients: 2, Difference: 2, MaxFailures: 2, RSSI: -75}}
	m.config = Config{Services: []Service{s}, Mobility: &p}
	m.known = map[string]cweng.APStatus{"a": {ID: "a", Online: true}, "b": {ID: "b", Online: true}}
	for _, ap := range []string{"a", "b"} {
		if _, err := m.allocate(ap, s.ID, 1, 3); err != nil {
			t.Fatal(err)
		}
	}
	for i := byte(1); i <= 2; i++ {
		m.clients.StationEvent(cweng.ClientEvent{MAC: [6]byte{2, 0, 0, 0, 0, i}, APID: "a", RadioID: 1, WLANID: 1, State: "connected", Kind: "associate", Seen: time.Now()})
	}
	mac := [6]byte{2, 0, 0, 0, 1, 1}
	if !m.admitClient("a", 1, 1, mac, nil) {
		t.Fatal("unknown coverage rejected")
	}
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: "b", RadioID: 1, WLANID: 1, Kind: "probe", Seen: time.Now()})
	m.observeBalanceProbe("b", time.Now(), mac)
	for i := 0; i < 2; i++ {
		if m.admitClient("a", 1, 1, mac, nil) {
			t.Fatal("overloaded AP did not yield")
		}
	}
	if !m.admitClient("a", 1, 1, mac, nil) {
		t.Fatal("failure limit blocks client permanently")
	}
	if len(m.clients.All()) != 2 {
		t.Fatal("probe created online client")
	}
	m.known["b"] = cweng.APStatus{ID: "b", Online: false}
	m.balance.ForgetAP("b")
	if !m.admitClient("a", 1, 1, mac, nil) {
		t.Fatal("offline target caused rejection")
	}
}
func TestRoamingSignalConversionUsesWholeReport(t *testing.T) {
	// _bstm_ngr_generate inlined in 4e6564: unequivocal encodings end
	// detection; ambiguous even RCPI requires RSNI>=61; conflict discards it.
	for _, tc := range []struct {
		rows  []capwap.RoamNeighborReport
		want  []int
		valid bool
	}{
		{[]capwap.RoamNeighborReport{{RCPI: 100}, {RCPI: 170}}, []int{-60, -25}, true},
		{[]capwap.RoamNeighborReport{{RCPI: 220}, {RCPI: 170}}, []int{-36, -86}, true},
		{[]capwap.RoamNeighborReport{{RCPI: 170, RSNI: 61}}, []int{-25}, true},
		{[]capwap.RoamNeighborReport{{RCPI: 170, RSNI: 60}}, []int{-86}, true},
		{[]capwap.RoamNeighborReport{{RCPI: 170, RSNI: 61}, {RCPI: 171, RSNI: 61}}, nil, false},
	} {
		got, valid := neighborSignals(tc.rows)
		if valid != tc.valid || !reflect.DeepEqual(got, tc.want) {
			t.Fatal(tc, got, valid)
		}
	}
	// Candidate conversion uses the raw signal for rate, and a separate
	// -10dB margin (floored at -95) for selection, at the actual adapter.
	m, _ := testController(t)
	ap := cweng.APStatus{ID: "a", Online: true, Capabilities: []cweng.RadioCapability{{RadioID: 1, Band: "5 GHz", TxStreams: 2, SupportAC: true}}, RadioStatistics: []cweng.RadioStatistics{{APRadioStatistics: capwap.APRadioStatistics{Radio: 1, Channel: 36}}}}
	for _, tc := range []struct{ raw, want int8 }{{-60, -70}, {-86, -95}} {
		n, ok := m.candidateLocked([6]byte{2, 1, 2, 3, 4, 5}, ap, 1, 1, [6]byte{}, tc.raw, true)
		if !ok || n.RSSI != tc.want {
			t.Fatal(tc, n, ok)
		}
	}
}

func TestMobilityRejectsZeroSilenceCount(t *testing.T) {
	p := defaultMobility()
	p.Silence = &RoamSilence{Count: 0, Seconds: 30}
	if err := p.validate(Config{}); err == nil {
		t.Fatal("zero silence count must be rejected; the AP parser fails count==0")
	}
	p.Silence = nil
	p.HighPerformanceSilence = &RoamSilence{Count: 0, Seconds: 30}
	if err := p.validate(Config{}); err == nil {
		t.Fatal("zero high-performance silence count must be rejected")
	}
}

func TestEnsureRuntimeV4DefaultsUsesOriginalMode(t *testing.T) {
	m := &Manager{}
	m.EnsureRuntimeV4Defaults()
	if m.config.Mobility == nil || m.config.Mobility.ModeSource != v4ModeSource || m.config.Mobility.NetworkMode != 1 || m.config.Mobility.CurrentMode != 1 {
		t.Fatalf("runtime mobility default = %+v", m.config.Mobility)
	}
}

func TestEnsureRuntimeV4DefaultsMigratesLegacyBandNavigation(t *testing.T) {
	m := &Manager{}
	m.config.BandNavigation = &BandNavigation{Threshold5G: 20, Difference: 4, MaxFailures: 10}
	p := defaultMobility()
	p.HighPerformanceSilence = &RoamSilence{Count: 3, Seconds: 30}
	m.config.Mobility = &p
	m.EnsureRuntimeV4Defaults()
	if !m.config.BandNavigation.Enabled {
		t.Fatal("legacy disabled/20/4/10 band navigation was not migrated to the 1.4.4 golden state")
	}
	if m.config.Mobility.HighPerformanceSilence == nil || *m.config.Mobility.HighPerformanceSilence != (RoamSilence{Count: 1, Seconds: 60}) {
		t.Fatal("legacy high-performance silence was not migrated to the 1.4.4 golden state", m.config.Mobility.HighPerformanceSilence)
	}
}

func TestEnsureRuntimeV4DefaultsPreservesExplicitBandNavigationPolicy(t *testing.T) {
	m := &Manager{}
	p := defaultMobility()
	m.config.Mobility = &p
	m.config.BandNavigation = &BandNavigation{Enabled: false, Threshold5G: 30, Difference: 4, MaxFailures: 10}
	m.EnsureRuntimeV4Defaults()
	if m.config.BandNavigation.Enabled || m.config.BandNavigation.Threshold5G != 30 {
		t.Fatal("explicit non-default V4 band navigation policy was overwritten", m.config.BandNavigation)
	}
}

func TestV4DefaultsMatchGoldenBandNavigationAndSilence(t *testing.T) {
	m := &Manager{}
	p := defaultMobility()
	m.config.Mobility = &p
	m.EnsureRuntimeV4Defaults()
	if got := m.config.BandNavigation.element().Value[10:]; !bytes.Equal(got, []byte{1, 20, 4, 10}) {
		t.Fatal("V4 band-navigation wire is not the golden 01 14 04 0a", got)
	}
	if got := effectiveRoamSilence(m.config.Mobility); got != (RoamSilence{Count: 1, Seconds: 60}) {
		t.Fatal("V4 high-performance silence is not the golden 1/60", got)
	}
}

func TestNewNormalizesAndPersistsLegacyV6AndBandNavigationConfig(t *testing.T) {
	dir := t.TempDir()
	raw := `{
  "band_navigation": {
    "enabled": false,
    "threshold_5g": 20,
    "difference": 4,
    "max_failures": 10
  },
  "mobility": {
    "mode_source": "tl-ac100-v6-1.0.3",
    "network_mode": 2,
    "high_performance_silence": {"count": 3, "seconds": 30},
    "silence": {"count": 3, "seconds": 30},
    "balance": [],
    "roaming": [],
    "default_roaming": {
      "11k": true,
      "11v": true,
      "11r": true,
      "2g": {"threshold_type": 3, "rssi_trigger": -75, "rssi_kick": false, "rssi_kick_threshold": -80, "rate_trigger": 20, "rate_kick": false, "rate_kick_threshold": 10},
      "5g": {"threshold_type": 3, "rssi_trigger": -60, "rssi_kick": false, "rssi_kick_threshold": -85, "rate_trigger": 20, "rate_kick": false, "rate_kick_threshold": 10},
      "check_interval": 1,
      "difference": 5,
      "blacklist_time": 2,
      "high_performance_rssi": -60,
      "statistics": true,
      "statistics_interval": 30
    }
  }
}`
	path := filepath.Join(dir, "controller.json")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := cweng.NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m, err := New(e, cweng.NewClientTable(), dir)
	if err != nil {
		t.Fatalf("New rejected legacy persisted config: %v", err)
	}
	if m.config.Mobility == nil || m.config.Mobility.ModeSource != v4ModeSource {
		t.Fatalf("ModeSource not normalized: %+v", m.config.Mobility)
	}
	if m.config.BandNavigation == nil || !m.config.BandNavigation.Enabled {
		t.Fatalf("legacy band navigation not migrated: %+v", m.config.BandNavigation)
	}
	if m.config.Mobility.HighPerformanceSilence == nil || *m.config.Mobility.HighPerformanceSilence != (RoamSilence{Count: 1, Seconds: 60}) {
		t.Fatalf("legacy high-performance silence not migrated: %+v", m.config.Mobility.HighPerformanceSilence)
	}
	savedBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(savedBytes, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Mobility == nil || saved.Mobility.ModeSource != v4ModeSource {
		t.Fatalf("normalized ModeSource not persisted: %+v", saved.Mobility)
	}
	if saved.BandNavigation == nil || !saved.BandNavigation.Enabled {
		t.Fatalf("migrated BandNavigation not persisted: %+v", saved.BandNavigation)
	}
	if saved.Mobility.HighPerformanceSilence == nil || *saved.Mobility.HighPerformanceSilence != (RoamSilence{Count: 1, Seconds: 60}) {
		t.Fatalf("migrated HighPerformanceSilence not persisted: %+v", saved.Mobility.HighPerformanceSilence)
	}
}

func TestEnsureRuntimeV4DefaultsPersistsNewDefaults(t *testing.T) {
	dir := t.TempDir()
	e, err := cweng.NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m, err := New(e, cweng.NewClientTable(), dir)
	if err != nil {
		t.Fatal(err)
	}
	m.EnsureRuntimeV4Defaults()
	savedBytes, err := os.ReadFile(filepath.Join(dir, "controller.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(savedBytes, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.BandNavigation == nil || !saved.BandNavigation.Enabled || saved.BandNavigation.Threshold5G != 20 || saved.BandNavigation.Difference != 4 || saved.BandNavigation.MaxFailures != 10 {
		t.Fatalf("default BandNavigation not persisted: %+v", saved.BandNavigation)
	}
	if saved.Mobility == nil || saved.Mobility.ModeSource != v4ModeSource {
		t.Fatalf("default Mobility not persisted: %+v", saved.Mobility)
	}
}
