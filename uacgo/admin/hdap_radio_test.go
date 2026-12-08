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

func TestHDAPRadioEditDoesNotRelatePeerAndRestoreIsNotAnEdit(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	low, high := "02:00:00:00:00:71", "02:00:00:00:00:73"
	addHDAPRadioPair(t, m, low, high, false)
	beforePeer, _ := json.Marshal(radioByHDAPTest(t, m.snapshot(), m.known[high], 1))
	if got := radioByHDAPTest(t, m.snapshot(), m.known[low], 1).Advanced.Bandwidth; got != 0 {
		t.Fatal("HDAP 2.4GHz base default must be20MHz", got)
	}
	for _, ch := range []int{1, 6, 11} {
		w := callManagement(t, m, "POST", "radios", RadioSetting{AP: low, Radio: 1, Channel: &ch})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		got := *radioByHDAPTest(t, m.snapshot(), m.known[low], 1).Channel
		want := ch
		if ch == 6 {
			want = 0
		}
		if got != want {
			t.Fatal("editor missed native channel substitution", ch, got)
		}
	}
	afterPeer, _ := json.Marshal(radioByHDAPTest(t, m.snapshot(), m.known[high], 1))
	if string(beforePeer) != string(afterPeer) {
		t.Fatal("ordinary radio edit was treated as inheritance")
	}
	backup := hdapConfigurationBackup(t, m)
	channel := 6
	backup.Config.Radios = []RadioSetting{{AP: low, Radio: 1, Channel: &channel}}
	target, _ := meshRestoreManager(t, t.TempDir())
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if *radioByHDAPTest(t, target.snapshot(), target.known[low], 1).Channel != 6 {
		t.Fatal("restore re-ran the RF editor")
	}
}

func TestHDAPCopyRadioRelatesOnlyPeerSubsetAndSkipsDisabledSource(t *testing.T) {
	m, _ := meshRestoreManager(t, t.TempDir())
	from, fromPeer, to, toPeer := "02:00:00:00:00:81", "02:00:00:00:00:83", "02:00:00:00:00:85", "02:00:00:00:00:87"
	addHDAPRadioPair(t, m, from, fromPeer, false)
	addHDAPRadioPair(t, m, to, toPeer, false)
	on, off, one, five, peerPower := true, false, 1, 161, 12
	src, target := defaultRadioAdvanced(hdapRadioCaps()[0]), defaultRadioAdvanced(hdapRadioCaps()[0])
	src.MaxClients, src.Fragmentation, src.ShortGI = 30, 1000, false
	target.Fragmentation, target.ShortGI = 1800, true
	m.config.Radios = []RadioSetting{{AP: from, Radio: 1, Enabled: &on, Channel: &one, Advanced: &src}, {AP: from, Radio: 2, Enabled: &off}, {AP: to, Radio: 2, Channel: &five}, {AP: toPeer, Radio: 1, Enabled: &off, Power: &peerPower, Advanced: &target}}
	if w := callManagement(t, m, "POST", "aps/"+from+"/copy", map[string]any{"targets": []string{to}, "radios": true}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg := m.snapshot()
	own, peer := radioByHDAPTest(t, cfg, m.known[to], 1), radioByHDAPTest(t, cfg, m.known[toPeer], 1)
	if *own.Channel != 1 || own.Advanced.Fragmentation != 1000 || *peer.Channel != 11 || peer.Advanced.MaxClients != 30 || peer.Advanced.Fragmentation != 1800 || !peer.Advanced.ShortGI || *peer.Enabled || *peer.Power != 12 {
		t.Fatal("copy failed to preserve native ownership of peer fields", own, peer)
	}
	if *radioByHDAPTest(t, cfg, m.known[to], 2).Channel != 161 {
		t.Fatal("disabled source radio overwrote target")
	}
	for _, bad := range []string{"opposite_direction", "different_model", "child_role"} {
		t.Run(bad, func(t *testing.T) {
			ap := m.known[toPeer]
			original := ap
			if bad == "different_model" {
				ap.ModelID++
			}
			if bad == "child_role" {
				ap.MeshDevice, ap.MeshParent = true, from
			}
			m.known[toPeer] = ap
			before, _ := json.Marshal(m.config)
			w := callManagement(t, m, "POST", "aps/"+from+"/copy", map[string]any{"targets": []string{to, toPeer}, "radios": true})
			after, _ := json.Marshal(m.config)
			if w.Code != 400 || string(before) != string(after) {
				t.Fatal("invalid second target partially committed", bad, w.Code, w.Body.String())
			}
			m.known[toPeer] = original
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
