package cweng

import "testing"

func TestRadioObservationControllerAndModelBounds(t *testing.T) {
	s := &Session{apEntry: &APEntry{RadioCount: 2, Capabilities: []RadioCapability{{RadioID: 1, MaxPower: 24}, {RadioID: 2, MaxPower: 60}}}}
	for _, tc := range []struct {
		name string
		b    []byte
		ok   bool
	}{
		{"DFS-not-in-AP-default-channel-list", []byte{2, 13, 100, 0, 27}, true},
		{"channel144", []byte{2, 13, 144, 0, 27}, true},
		{"invalid-channel14", []byte{1, 12, 14, 0, 20}, false},
		{"invalid-channel37", []byte{2, 13, 37, 0, 20}, false},
		{"global-power-ceiling", []byte{2, 13, 36, 0, 51}, false},
		{"model-power-ceiling", []byte{1, 12, 6, 0, 25}, false},
		{"zero-channel-skips-global-ceiling", []byte{2, 13, 0, 0, 55}, true},
		{"unknown-channel-still-checks-model-power", []byte{1, 12, 255, 0, 25}, false},
		{"unknown-model-radio", []byte{3, 13, 36, 0, 20}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := parseRadioObservation(s, tc.b)
			if ok != tc.ok {
				t.Fatalf("valid=%v, want %v", ok, tc.ok)
			}
		})
	}
	s.apEntry.Capabilities = nil
	if _, ok := parseRadioObservation(s, []byte{1, 12, 6, 0, 20}); ok {
		t.Fatal("missing APDB radio updated state")
	}
}

func TestRadioObservationKeepsProtocolPowerBoundSeparateFromPhysicalControls(t *testing.T) {
	cap := effectiveRadioPower(RadioCapability{RadioID: 1, MaxPower: 30, RealMaxPower: 24}, true)
	s := &Session{apEntry: &APEntry{RadioCount: 1, Capabilities: []RadioCapability{cap}}}
	if _, ok := parseRadioObservation(s, []byte{1, 6, 6, 0, 27}); !ok {
		t.Fatal("physical RRM power replaced the protocol report ceiling")
	}
	if _, ok := parseRadioObservation(s, []byte{1, 6, 6, 0, 31}); ok {
		t.Fatal("APDB maxTxPower bound omitted")
	}
}
