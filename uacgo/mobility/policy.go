package mobility

// DefaultStationPHY is the V4 1.4.4 no-capability station tuple.
func DefaultStationPHY(band int) PHY {
	if band == 1 {
		return PHY{2, 2, 2, 9}
	}
	return PHY{0, 1, 1, 7}
}

func StationPHY(word uint32, width int8, band int) PHY {
	nss, mode, mcs := uint8(word&15), uint8(word>>4&15), uint8(word>>8)
	if nss < 1 || nss > 16 || mode > 4 || mcs > 13 {
		return DefaultStationPHY(band)
	}
	return PHY{ObservedBandwidth(int(width), band), nss, mode, mcs}
}

// RadioMode follows the V4 1.4.4 estimator: automatic mode (-1) probes AX then
// AC without adding a BE probe; explicit configured 12/13 are EHT.
func RadioMode(configured int, ac, ax, be bool) uint8 {
	switch configured {
	case -1:
		if ax {
			return 3
		}
		if ac {
			return 2
		}
		return 1
	case 0, 1, 2, 5:
		return 0
	case 3, 4, 6, 7:
		return 1
	case 8, 9:
		return 2
	case 10, 11:
		return 3
	case 12, 13:
		return 4
	}
	return 1
}

func CandidateRate(rssi int8, station, radio PHY, band int, mesh bool, backhaulMbps int) int {
	const base = 95
	if int(rssi) <= -base {
		return 0
	}
	rate := EstimateRate(uint8(int(rssi)+base), CandidatePHY(station, radio), band)
	if !mesh {
		return rate
	}
	if backhaulMbps <= 0 || rate == 0 {
		return 0
	}
	return int(int32(rate) * int32(backhaulMbps) / (int32(rate) + int32(backhaulMbps)))
}

func (s StationCapabilities) PHYFor(band int) PHY {
	if band < 0 || band > 1 || !s.Ready[band] {
		return DefaultStationPHY(band)
	}
	return StationPHY(s.Word[band], s.Width[band], band)
}
