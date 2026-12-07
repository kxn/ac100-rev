package cweng

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRadioFrequencyViewPreservesAdvertisedProfilesAndPhysicalPower(t *testing.T) {
	low := RadioCapability{RadioID: 1, Band: "2.4 GHz", Source: "private51", MinPower: 1, MaxPower: 20, RealMaxPower: 24, Channels: []int{1, 6}, ControlFeatures: map[string]bool{"twt": true}, AXDefaults: &RadioFeatureDefaults{TWT: 1}}
	low.Alternate = &RadioCapability{RadioID: 1, Band: "5 GHz", MinPower: 2, MaxPower: 18, RealMinPower: 5, RealMaxPower: 28, Channels: []int{36, 149}, Modes: []int{9}}
	ap := APStatus{Capabilities: []RadioCapability{low}, GeneralCapabilities: []uint32{0, 1 << 6}}
	before, _ := json.Marshal(ap)
	next, ok := ap.WithRadioBand(1, "5 GHz")
	if !ok {
		t.Fatal("advertised alternate rejected")
	}
	c := next.Capabilities[0]
	if c.Band != "5 GHz" || c.DefaultBand != "2.4 GHz" || c.Source != "private51" || c.MinPower != 5 || c.MaxPower != 28 || c.ProtocolMaxPower != 18 || !c.ControlFeatures["twt"] || c.AXDefaults.TWT != 1 || !reflect.DeepEqual(c.Channels, []int{36, 149}) {
		t.Fatal("alternate was not finalized with AP context", c)
	}
	if c.Alternate == nil || c.Alternate.Band != "2.4 GHz" || c.Alternate.Alternate != nil {
		t.Fatal("original band was lost or a cycle introduced", c)
	}
	for i := 0; i < 20; i++ {
		var band = "5 GHz"
		if i%2 == 0 {
			band = "2.4 GHz"
		}
		next, ok = next.WithRadioBand(1, band)
		if !ok || next.Capabilities[0].DefaultBand != "2.4 GHz" || next.Capabilities[0].Band != band {
			t.Fatal("repeated projections lost the original profile", i, next)
		}
		if _, err := json.Marshal(next); err != nil {
			t.Fatal("projection introduced a recursive profile", err)
		}
	}
	after, _ := json.Marshal(ap)
	if string(before) != string(after) {
		t.Fatal("shared advertised model was modified")
	}
	if _, ok := ap.WithRadioBand(1, "6 GHz"); ok {
		t.Fatal("unadvertised frequency accepted")
	}
	if _, ok := ap.WithRadioBand(2, "5 GHz"); ok {
		t.Fatal("unadvertised radio accepted")
	}
}
