package mobility

import "testing"

func TestFirmwarePolicyUsesV4PHYDefaultsAndSignalBase(t *testing.T) {
	if DefaultStationPHY(0) != (PHY{0, 1, 1, 7}) || DefaultStationPHY(1) != (PHY{2, 2, 2, 9}) {
		t.Fatal("V4 default tuples changed")
	}
	p := PHY{0, 1, 1, 7}
	// 2G HT: SNR20 ->43+floor(14/3)*2=51.
	if a := CandidateRate(-75, p, p, 0, false, 0); a != 51 {
		t.Fatal("active V4 candidate signal base is -95", a)
	}
	if CandidateRate(-95, p, p, 0, false, 0) != 0 || CandidateRate(-90, p, p, 0, false, 0) == 0 {
		t.Fatal("low-signal boundary changed")
	}
	if RadioMode(-1, true, true, true) != 3 || RadioMode(12, true, true, true) != 4 || RadioMode(13, true, true, true) != 4 {
		t.Fatal("explicit BE configuration modes or auto-mode probe boundary changed")
	}
	// 1.4.4 V4 rate estimator treats configured 11be modes as EHT instead of HT.
	radio := PHY{Bandwidth: 2, NSS: 2, Mode: 4, MCS: 11}
	station := PHY{Bandwidth: 2, NSS: 2, Mode: 4, MCS: 11}
	eht := CandidateRate(-60, station, radio, 1, false, 0)
	ht := CandidateRate(-60, station, PHY{Bandwidth: 2, NSS: 2, Mode: 1, MCS: 11}, 1, false, 0)
	if eht <= 0 || eht <= ht {
		t.Fatalf("V4 EHT estimate %d must exceed HT fallback %d", eht, ht)
	}
	var c StationCapabilities
	if c.PHYFor(1) != DefaultStationPHY(1) {
		t.Fatal("statistics fallback ignored V4 defaults")
	}
	c.Observe(1, 0x942, 3)
	if c.PHYFor(1) != StationPHY(0x942, 3, 1) {
		t.Fatal("valid observed tuple changed")
	}
}

func v4Selection() V4Selection {
	return V4Selection{CurrentRSSI: -70, CurrentBand: 1, ActualMode: 2, ThresholdType2G: 1, ThresholdType5G: 1, RSSI2G: -75, RSSI5G: -80, Difference: 8}
}

func TestV4SelectionStrictThresholdsDirectionalDeltaAndMode(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		mode, source, target int
		current, neighbor    int8
		load                 uint8
		want                 bool
	}{
		{"same-band-equal-delta", 2, 1, 1, -70, -62, 0, true},
		{"same-band-below-delta", 2, 1, 1, -70, -63, 0, false},
		{"five-to-two-extra-five", 2, 1, 0, -70, -57, 0, true},
		{"five-to-two-below-extra", 2, 1, 0, -70, -58, 0, false},
		{"two-to-five-equal", 2, 0, 1, -60, -60, 0, true},
		{"two-to-five-weaker", 2, 0, 1, -60, -61, 0, false},
		{"strict-rssi-equality", 2, 0, 1, -90, -80, 0, false},
		{"load-equality", 2, 0, 1, -90, -60, 85, true},
		{"load-over", 2, 0, 1, -90, -60, 86, false},
		{"high-mode-skips-absolute-gates", 1, 0, 1, -95, -90, 99, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := v4Selection()
			s.ActualMode, s.CurrentBand, s.CurrentRSSI = tc.mode, tc.source, tc.current
			n := Candidate{Band: tc.target, RSSI: tc.neighbor, Load: tc.load}
			got := s.Select([]Candidate{n}, func(Candidate) bool { return true })
			if (len(got) == 1) != tc.want {
				t.Fatal(got)
			}
		})
	}
}

func TestV4SelectionBandPriorityUnknownRatesAndPseudoAssociation(t *testing.T) {
	s := v4Selection()
	s.CurrentRSSI = -90
	rows := []Candidate{{AP: "fast-two", Band: 0, RSSI: -40, Rate: 1200}, {AP: "zero-five", Band: 1, RSSI: -50, Rate: 0}}
	got := s.Select(rows, func(Candidate) bool { return true })
	if len(got) != 2 || got[0].AP != "zero-five" {
		t.Fatal("V4 selection must not apply a global rate-gain selector", got)
	}
	rows = []Candidate{{AP: "known", Band: 1, RSSI: -49, Rate: 100}, {AP: "unknown", Band: 1, RSSI: -50, Rate: -1}}
	got = s.Select(rows, func(Candidate) bool { return true })
	if len(got) != 2 || got[0].AP != "unknown" {
		t.Fatal("unknown comparator branch changed", got)
	}
	rows[0].RSSI = -40
	got = s.Select(rows, func(n Candidate) bool { return n.AP != "known" })
	if len(got) != 1 || got[0].AP != "unknown" {
		t.Fatal("rejected pseudo-association consumed the next slot", got)
	}
	rows = nil
	for i := 0; i < 6; i++ {
		rows = append(rows, Candidate{Band: 1, RSSI: -40, Rate: 100 + i})
	}
	if got := s.Select(rows, func(Candidate) bool { return true }); len(got) != 4 || got[0].Rate != 105 {
		t.Fatal("compiled four-candidate limit/order changed", got)
	}
}
