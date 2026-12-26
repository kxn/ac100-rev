package admin

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

func hdapRadioCaps() []cweng.RadioCapability {
	return []cweng.RadioCapability{
		{RadioID: 1, Band: "2.4 GHz", Channels: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}, Modes: []int{6}, Bandwidths: []int{0, 1, 2}, MaxClients: 100, MaxSSID: 8, MinPower: 1, MaxPower: 20},
		{RadioID: 2, Band: "5 GHz", Channels: []int{149, 161}, Modes: []int{9}, Bandwidths: []int{0, 1, 2}, SupportAC: true, MaxClients: 100, MaxSSID: 8, MinPower: 1, MaxPower: 18},
	}
}

func radioByHDAPTest(t *testing.T, cfg Config, ap cweng.APStatus, id uint8) RadioSetting {
	t.Helper()
	for _, r := range effectiveRadioConfigBase(cfg, ap).Radios {
		if r.AP == ap.ID && r.Radio == id {
			return r
		}
	}
	t.Fatal("radio missing", ap.ID, id)
	return RadioSetting{}
}

func addHDAPRadioPair(t *testing.T, m *Manager, low, high string, upperFirst bool) {
	t.Helper()
	mac, peer, direction := low, high, uint32(1)
	if upperFirst {
		mac, peer, direction = high, low, 2
	}
	entry := &cweng.APEntry{MAC: mac, HDAPPeerMAC: peer, HDAPDirection: direction, HDAPPairReported: true, HDAPModel: true, ModelID: 123, Model: "HDAPTest", HardwareVersion: "1.0", Capabilities: hdapRadioCaps(), GeneralCapabilities: []uint32{1<<1 | 1<<9 | 1<<21, 1 << 29}, ConnectionTime: time.Now()}
	if err := m.UpsertPreparedAP(entry, func() error { return nil }, func(e *cweng.APEntry, first bool) error {
		return m.registerAPJoin(e.OfflineStatus(), first)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHDAPRelatedRadioCopiesOnlyNativeFields(t *testing.T) {
	on, off, power, peerPower, level, peerLevel := true, false, 8, 15, 4, 9
	sa, pa := defaultRadioAdvanced(hdapRadioCaps()[0]), defaultRadioAdvanced(hdapRadioCaps()[0])
	sa.MaxClients, sa.ShortGI, sa.Beacon, sa.Fragmentation, sa.RTS = 32, false, 200, 1000, 1100
	sa.BroadcastProbe, sa.RSSIRestrict, sa.RSSIThreshold, sa.RSSIKick, sa.RSSIKickThreshold = false, true, -65, true, -75
	sa.DCS = &DCSConfig{Mode: 1, Interval: 19, Online: true, Occupancy: 61, Tolerance: 7, Reselect: true}
	sa.Reject = &AdmissionControl{Enabled: true, Threshold: -70, Difference: 3}
	pa.Reject = &AdmissionControl{Enabled: false, Threshold: -80, Difference: 9}
	pa.MaxClients, pa.Mode, pa.WMM = 60, 1, false
	pa.DCS = &DCSConfig{Mode: 0, Interval: 8, Occupancy: 50, Tolerance: 20}
	source := RadioSetting{AP: "source", Radio: 1, Enabled: &on, Power: &power, PowerLevel: &level, Advanced: &sa}
	peer := RadioSetting{AP: "peer", Radio: 1, Enabled: &off, Power: &peerPower, PowerLevel: &peerLevel, Advanced: &pa}
	before, _ := json.Marshal(peer)
	for _, mapping := range [][2]int{{0, 0}, {1, 11}, {11, 1}, {6, 0}, {149, 161}, {161, 149}, {36, 149}, {165, 149}} {
		channel := mapping[0]
		source.Channel = &channel
		got := hdapRelatedRadio(source, peer)
		want := pa
		want.Mode, want.Bandwidth, want.MaxClients = sa.Mode, sa.Bandwidth, sa.MaxClients
		want.WMM, want.BroadcastProbe, want.DCS = sa.WMM, sa.BroadcastProbe, sa.DCS
		want.RSSIRestrict, want.RSSIThreshold, want.RSSIKick, want.RSSIKickThreshold = sa.RSSIRestrict, sa.RSSIThreshold, sa.RSSIKick, sa.RSSIKickThreshold
		if *got.Channel != mapping[1] || !reflect.DeepEqual(got.Advanced, &want) || got.Enabled == nil || *got.Enabled || *got.Power != peerPower || *got.PowerLevel != peerLevel || got.AP != peer.AP {
			t.Fatal("native narrow inheritance differs", mapping, got)
		}
		if got.Advanced.DCS == source.Advanced.DCS {
			t.Fatal("peer DCS shares mutable source preferences")
		}
	}
	after, _ := json.Marshal(peer)
	if string(before) != string(after) {
		t.Fatal("planning modified the input peer")
	}
}

func TestHDAPTemplateRadioOrderAndDisabledParentSurviveReconnect(t *testing.T) {
	for _, upper := range []bool{false, true} {
		t.Run(map[bool]string{false: "low_first", true: "high_first"}[upper], func(t *testing.T) {
			m, _ := meshRestoreManager(t, t.TempDir())
			on, off, channel, five := true, false, 1, 149
			a := defaultRadioAdvanced(hdapRadioCaps()[0])
			a.Bandwidth, a.MaxClients = 0, 33
			m.config.Templates = []APTemplate{{ID: "defaults", Name: "Defaults", ModelID: 123, ApplyOnJoin: true, Options: APOptions{Radios: []RadioSetting{{Radio: 1, Enabled: &on, Channel: &channel, Advanced: &a}, {Radio: 2, Enabled: &off, Channel: &five}}}}}
			low, high := "02:00:00:00:00:61", "02:00:00:00:00:63"
			addHDAPRadioPair(t, m, low, high, upper)
			cfg := m.snapshot()
			lo, hi := m.known[low], m.known[high]
			if *radioByHDAPTest(t, cfg, lo, 1).Channel != 11 || *radioByHDAPTest(t, cfg, hi, 1).Channel != 1 {
				t.Fatal("second template inheritance did not determine native final channel order", cfg.Radios)
			}
			for _, ap := range []cweng.APStatus{lo, hi} {
				r := radioByHDAPTest(t, cfg, ap, 2)
				if !*r.Enabled || *r.Channel != 0 || radioByHDAPTest(t, cfg, ap, 1).Advanced.MaxClients != 33 {
					t.Fatal("disabled template radio replaced child defaults or copied the wrong fields", r)
				}
			}
			m.config.Templates[0].Options.Radios[0].Channel = &five
			addHDAPRadioPair(t, m, low, high, !upper)
			cfg = m.snapshot()
			if *radioByHDAPTest(t, cfg, lo, 1).Channel != 11 || *radioByHDAPTest(t, cfg, hi, 1).Channel != 1 {
				t.Fatal("peer's later Join re-inherited a changed template")
			}
			restored, _ := meshRestoreManager(t, filepath.Dir(m.path))
			if *radioByHDAPTest(t, restored.snapshot(), restored.known[low], 1).Channel != 11 {
				t.Fatal("restart lost inherited peer RF result")
			}
		})
	}
}

func TestCreationTemplateControlParametersApplyOnlyToRootRoles(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	on, off := true, false
	echo := uint8(30)
	m.config.Templates = []APTemplate{{ID: "root", Name: "RootDefaults", ModelID: 123, ApplyOnJoin: true, Group: "root-group", Options: APOptions{LED: &on, EchoSeconds: &echo, Radios: []RadioSetting{{Radio: 1, Enabled: &off}}}}}
	for _, hdap := range []bool{false, true} {
		ap := cweng.APStatus{ID: "child", ModelID: 123, Model: "AP", MeshDevice: true, MeshParent: "parent", ProductType: 1, HDAPModel: hdap, Encapsulated: true, Capabilities: hdapRadioCaps()}
		p, _, err := m.initialAPProfileLocked(m.config, ap, true)
		if err != nil || p.InitialTemplate != "" || p.Group == "root-group" || p.Options.LED != nil || p.Options.EchoSeconds != nil || len(p.Options.Radios) != 0 {
			t.Fatal("root template leaked into a child creation listener", hdap, p, err)
		}
	}
	ap := cweng.APStatus{ID: "root", ModelID: 123, Model: "AP", Capabilities: hdapRadioCaps()}
	p, _, err := m.initialAPProfileLocked(m.config, ap, true)
	if err != nil || p.InitialTemplate != "root" || p.Options.LED == nil || !*p.Options.LED || len(p.Options.Radios) != 0 {
		t.Fatal("root template or disabled-radio gate differs", p, err)
	}
}

func TestHDAPV4RRMReportsTheStoredAutoChannelAndPowerOnlyKeepsIt(t *testing.T) {
	ap := cweng.APStatus{ID: "hdap", HDAPModel: true, Capabilities: hdapRadioCaps()[:1]}
	rule := v4RRMRule()
	rule.Power = false
	rule.Band2G.Bandwidth = 0
	r, err := newRRMRunForRule([]rrmNode{{AP: ap, Cap: ap.Capabilities[0], BandID: 0, Band: rule.Band2G}}, rule)
	if err != nil {
		t.Fatal(err)
	}
	r.channels[0], r.v4.channelOK[0] = 6, true
	old := 1
	stored := RadioSetting{AP: ap.ID, Radio: 1, Channel: &old}
	setNativeRFChannel(&stored, 0)
	cfg := Config{Radios: []RadioSetting{stored}}
	changes, err := r.changes(rule, cfg)
	if err != nil || len(changes) != 1 || changes[0].Channel != 0 || changes[0].Setting.Channel == nil || *changes[0].Setting.Channel != 0 {
		t.Fatal("RRM verification would wait for6 although native setter stores auto", changes, err)
	}
	if nativeRFChannel(changes[0].Setting) != -1 || nativeRFChannel(cfg.Radios[0]) != 1 {
		t.Fatal("RRM's channel setter left an obsolete native0 or mutated the input")
	}
	// A TPC-only call must not run the channel gate over an old saved6.
	rule.Channel, rule.Power = false, true
	r.v4.channelOK[0], r.v4.powerOK[0] = false, true
	old = 6
	changes, err = r.changes(rule, cfg)
	if err != nil || len(changes) != 1 || changes[0].Channel != 6 {
		t.Fatal("power-only application changed the channel", changes, err)
	}
	old = 0
	changes, err = r.changes(rule, cfg)
	if err != nil || len(changes) != 1 || nativeRFChannel(changes[0].Setting) != 0 {
		t.Fatal("TPC-only callback rewrote native0 as auto -1", changes, err)
	}
}

func TestAPCopyRadioListenerUsesTargetCount(t *testing.T) {
	m, source, target := copyFixture(t)
	cap := hdapRadioCaps()[1]
	a := defaultRadioAdvanced(cap)
	channel := 149
	ap := m.known[source]
	ap.Capabilities = append(ap.Capabilities, cap)
	m.known[source] = ap
	m.config.Radios = append(m.config.Radios, RadioSetting{AP: source, Radio: 2, Channel: &channel, Advanced: &a})
	w := callManagement(t, m, "POST", "aps/"+source+"/copy", map[string]any{"targets": []string{target}, "radios": true})
	if w.Code != 202 {
		t.Fatal("extra parent radio was treated as a missing target radio", w.Code, w.Body.String())
	}
	for _, r := range m.config.Radios {
		if r.AP == target && r.Radio == 2 {
			t.Fatal("copy created an extra target radio", r)
		}
	}
}
