package admin

import (
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func copyFixture(t *testing.T) (*Manager, string, string) {
	t.Helper()
	m, _ := testController(t)
	source, target := "02:00:00:00:00:01", "02:00:00:00:00:02"
	cap := cweng.RadioCapability{RadioID: 1, Band: "2.4 GHz", Channels: []int{1, 6, 11}, Modes: []int{6}, Bandwidths: []int{0, 2}, MaxClients: 128, MinPower: 1, MaxPower: 30}
	for _, id := range []string{source, target} {
		m.known[id] = cweng.APStatus{ID: id, Model: "AP", Capabilities: []cweng.RadioCapability{cap}, GeneralCapabilities: []uint32{0, 0, 1 << 28}, RadioModes: []cweng.RadioMode{{ID: 7}}}
	}
	a, b, c := 6, 1, 11
	echo := uint8(30)
	m.config.Groups = []APGroup{{ID: "source-group", Name: "Source group", Options: APOptions{EchoSeconds: &echo, Radios: []RadioSetting{{Radio: 1, Channel: &a}}}}, {ID: "target-group", Name: "Target group", Options: APOptions{Radios: []RadioSetting{{Radio: 1, Channel: &b}}}}}
	m.config.APProfiles = []APProfile{{AP: source, Name: "Source", Group: "source-group", Options: APOptions{RFMode: &APRFMode{Enabled: true, ID: 7}, Radios: []RadioSetting{{Radio: 1, Channel: &c}}}}, {AP: target, Name: "Target", Location: "Keep location", Group: "target-group", Options: APOptions{RFMode: &APRFMode{Enabled: false, ID: 7}, Radios: []RadioSetting{{Radio: 1, Channel: &b}}}}}
	power1, power2 := 10, 5
	m.config.Radios = []RadioSetting{{AP: source, Radio: 1, Power: &power1}, {AP: target, Radio: 1, Channel: &a, Power: &power2}}
	return m, source, target
}

func TestAPCopyWithoutRadiosPreservesTargetMembershipAndRadioLayers(t *testing.T) {
	m, source, target := copyFixture(t)
	w := callManagement(t, m, "POST", "aps/"+source+"/copy", map[string]any{"targets": []string{target}, "radios": false})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	p := m.config.APProfiles[1]
	if p.Name != "Source" || p.Location != "Keep location" || p.Group != "target-group" || p.Options.EchoSeconds == nil || *p.Options.EchoSeconds != 30 {
		t.Fatal("copy lost identity/group or ignored effective source settings", p)
	}
	if p.Options.RFMode == nil || p.Options.RFMode.Enabled || len(p.Options.Radios) != 1 || *p.Options.Radios[0].Channel != 1 {
		t.Fatal("unchecked radio option copied source RF settings", p.Options)
	}
	for _, r := range effectiveRadioConfig(m.config, m.known[target]).Radios {
		if r.AP == target && (*r.Channel != 6 || *r.Power != 5) {
			t.Fatal("target effective radio changed", r)
		}
	}
}

func TestAPCopyNamesAndResetOnlyAfterDurableBatch(t *testing.T) {
	t.Run("online_commit_and_reset", func(t *testing.T) {
		m, e := testController(t)
		fake, ap := newDeferredAP(t, e)
		source := ap
		source.ID, source.MAC, source.Online = "02:00:00:00:00:e1", "02:00:00:00:00:e1", false
		m.known[source.ID], m.known[ap.ID] = source, ap
		m.config.APProfiles = []APProfile{{AP: source.ID, Name: "Copied name"}, {AP: ap.ID, Name: "Old name", Location: "Keep"}}
		path := m.path
		observed := make(chan Config, 4)
		fake.mu.Lock()
		fake.onCommand = func(p *capwap.ParsedPacket) {
			if p.Control.MsgType != 17 {
				return
			}
			b, _ := os.ReadFile(path)
			var cfg Config
			_ = json.Unmarshal(b, &cfg)
			observed <- cfg
		}
		fake.mu.Unlock()
		w := callManagement(t, m, "POST", "aps/"+source.ID+"/copy", map[string]any{"targets": []string{ap.ID, "absent"}})
		if w.Code != 400 {
			t.Fatal("bad batch accepted", w.Code)
		}
		m.path = t.TempDir() // A directory cannot be replaced by atomicJSON.
		w = callManagement(t, m, "POST", "aps/"+source.ID+"/copy", map[string]any{"targets": []string{ap.ID}})
		m.path = path
		if w.Code != 400 || hdapProfileForNameTest(t, m.snapshot(), ap.ID).Name != "Old name" {
			t.Fatal("failed persistence published a copy", w.Code, w.Body.String())
		}
		w = callManagement(t, m, "POST", "aps/"+source.ID+"/copy", map[string]any{"targets": []string{ap.ID}})
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		select {
		case cfg := <-observed:
			if p := hdapProfileForNameTest(t, cfg, ap.ID); p.Name != "Copied name" || p.Location != "Keep" {
				t.Fatal("Reset preceded the durable copy", p)
			}
		case <-time.After(time.Second):
			t.Fatal("no native control Reset after copy")
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		resets := 0
		for _, p := range fake.packets {
			if p.Control.MsgType == 17 {
				resets++
			}
		}
		if resets != 1 {
			t.Fatal("rejected or failed batch emitted Reset", resets)
		}
	})
	t.Run("hdap_base_and_peer", func(t *testing.T) {
		m, _ := meshRestoreManager(t, t.TempDir())
		from, fromPeer, to, toPeer := "02:00:00:00:00:81", "02:00:00:00:00:83", "02:00:00:00:00:85", "02:00:00:00:00:87"
		addHDAPRadioPair(t, m, from, fromPeer, false)
		addHDAPRadioPair(t, m, to, toPeer, false)
		setAPName(&m.config, from, "Nested_02_01")
		setAPName(&m.config, fromPeer, "Nested_02_02")
		w := callManagement(t, m, "POST", "aps/"+from+"/copy", map[string]any{"targets": []string{to}})
		if w.Code != 202 || m.apDisplayName(to) != "Nested_02_01" || m.apDisplayName(toPeer) != "Nested_02_02" {
			t.Fatal("copy did not use native three-byte base and paired setter", w.Code, w.Body.String())
		}
	})
}

func TestAPCopyWithRadiosIncludesSourceInheritanceAndIsAtomicAcrossTargets(t *testing.T) {
	m, source, target := copyFixture(t)
	bad := "02:00:00:00:00:03"
	ap := m.known[target]
	ap.ID = bad
	ap.Capabilities = append([]cweng.RadioCapability{}, ap.Capabilities...)
	ap.Capabilities[0].Channels = []int{1, 6}
	m.known[bad] = ap
	before, _ := json.Marshal(m.config)
	w := callManagement(t, m, "POST", "aps/"+source+"/copy", map[string]any{"targets": []string{target, bad}, "radios": true})
	after, _ := json.Marshal(m.config)
	if w.Code != 400 || string(before) != string(after) {
		t.Fatal("failed batch left partial configuration", w.Code, w.Body.String())
	}
	w = callManagement(t, m, "POST", "aps/"+source+"/copy", map[string]any{"targets": []string{target}, "radios": true})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, r := range effectiveRadioConfig(m.config, m.known[target]).Radios {
		if r.AP == target && (r.Channel == nil || *r.Channel != 11 || r.Power == nil || *r.Power != 10) {
			t.Fatal("copy ignored inherited source RF", r)
		}
	}
	if m.config.APProfiles[1].Group != "target-group" {
		t.Fatal("copy moved target to source group")
	}
}
