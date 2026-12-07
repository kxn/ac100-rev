package admin

import (
	"testing"
	"uacgo/cweng"
)

func meshRadioPeer(id string, n int) cweng.APStatus {
	ap := cweng.APStatus{ID: id, Radios: n}
	for i := 1; i <= n; i++ {
		c := cweng.RadioCapability{RadioID: uint8(i), Band: "5 GHz", MaxSSID: 8, MaxClients: 128, MinPower: 3, MaxPower: 24, Modes: []int{7}, Bandwidths: []int{0, 1, 2}, Channels: []int{36, 40, 100, 149}}
		if i == 1 {
			c.Band = "2.4 GHz"
			c.Modes = []int{6}
			c.Channels = []int{1, 6, 11}
		}
		ap.Capabilities = append(ap.Capabilities, c)
	}
	return ap
}
func TestMeshRadioCallbacksMapBandOrdinalsAndCopyOnlyControlledFields(t *testing.T) {
	for _, tc := range []struct {
		mode          uint8
		channel       int
		first, second int
	}{{0, 40, 40, 149}, {0, 149, 36, 149}, {0, 0, 0, 0}, {2, 40, 40, 149}} {
		parent, child := meshRadioPeer("cap", 2), meshRadioPeer("re", 3)
		child.MeshParent = parent.ID
		off, on := false, true
		level := 3
		rootAdv := defaultRadioAdvanced(parent.Capabilities[1])
		rootAdv.Mode = 13
		rootAdv.Bandwidth = 5
		rootAdv.MaxClients = 256
		childAdv := defaultRadioAdvanced(child.Capabilities[1])
		childAdv.Beacon = 777
		cfg := Config{Mesh: &MeshConfig{BackhaulMode: tc.mode}, meshInventory: map[string]cweng.APStatus{parent.ID: parent, child.ID: child}, Radios: []RadioSetting{
			{AP: parent.ID, Radio: 2, Enabled: &off, Channel: &tc.channel, PowerLevel: &level, Advanced: &rootAdv},
			{AP: child.ID, Radio: 2, Enabled: &on, Advanced: &childAdv},
			{AP: child.ID, Radio: 3, Enabled: &on, Advanced: &childAdv},
		}}
		got := effectiveRadioConfig(cfg, child)
		seen := 0
		for _, r := range got.Radios {
			if r.AP != child.ID || r.Radio == 1 {
				continue
			}
			seen++
			want := tc.first
			if r.Radio == 3 {
				want = tc.second
			}
			if r.Enabled == nil || *r.Enabled || r.Channel == nil || *r.Channel != want || r.Advanced.MaxClients != 128 || r.Advanced.Beacon != 777 {
				t.Fatalf("Mesh callback mapping %+v: %+v", tc, r)
			}
			copies := tc.channel == 0 || r.Radio == 2 && tc.channel == 40 || r.Radio == 3 && tc.channel == 149
			if copies && (r.Advanced.Mode != 7 || r.Advanced.Bandwidth != 2 || r.PowerLevel == nil || *r.PowerLevel != 3) {
				t.Fatal("missing model capability fallback", r)
			}
		}
		if seen != 2 || !*cfg.Radios[1].Enabled {
			t.Fatal("Mesh inheritance mutated input configuration")
		}
		if !radioDisabled(got, child.ID, 3) {
			t.Fatal("admission ignored Mesh radio disable")
		}
	}
}
func TestMeshRadioBandOrdinalUsesLastParentOnlyForRemainingChildren(t *testing.T) {
	parent, child := meshRadioPeer("cap", 3), meshRadioPeer("re", 4)
	want := map[uint8]uint8{1: 1, 2: 2, 3: 3, 4: 3}
	for _, c := range child.Capabilities {
		if got := meshParentRadio(c, parent, child); got != want[c.RadioID] {
			t.Fatal("wrong callback frequency index", c.RadioID, got)
		}
	}
	child.MeshParent = "loop"
	parent.ID = "loop"
	parent.MeshParent = child.ID
	if _, ok := meshRootForRadio(Config{meshInventory: map[string]cweng.APStatus{child.ID: child, parent.ID: parent}}, child); ok {
		t.Fatal("cyclic parent metadata admitted")
	}
}

func TestMeshRadioAbsolutePowerOverrideUsesCAPLevelInChildRange(t *testing.T) {
	parent, child := meshRadioPeer("cap", 2), meshRadioPeer("re", 2)
	child.MeshParent = parent.ID
	child.Capabilities[1].MinPower, child.Capabilities[1].MaxPower = 1, 10
	power := 10 // CAP 3..24 dBm -> level4; child 1..10 -> 4 dBm.
	cfg := Config{Mesh: &MeshConfig{BackhaulMode: 2}, meshInventory: map[string]cweng.APStatus{parent.ID: parent}, Radios: []RadioSetting{{AP: parent.ID, Radio: 2, Power: &power}}}
	got := effectiveRadioConfig(cfg, child)
	for _, r := range got.Radios {
		if r.AP == child.ID && r.Radio == 2 {
			if r.PowerLevel == nil || *r.PowerLevel != 4 || r.Power == nil || *r.Power != 4 {
				t.Fatal("Mesh copied absolute power instead of CAP level", r)
			}
			return
		}
	}
	t.Fatal("missing derived child radio")
}
