package mobility

// V4AutomaticLimits are policy thresholds from _wsta_roam_read_config's
// profile lookup (apmng_roma); they are not the AC hardware capacity limits.
type V4AutomaticLimits struct {
	APs      int `json:"aps"`
	Stations int `json:"stations"`
}

func V4DefaultAutomaticLimits() V4AutomaticLimits { return V4AutomaticLimits{APs: 5, Stations: 30} }

// V4CheckMode is check_cur_wireless_network_mode@486994. Ordinary startup
// checks must not promote an automatic controller already in mode2.
func V4CheckMode(configured, current int, manual bool, aps, stations int, limits V4AutomaticLimits) int {
	if configured == 1 || configured == 2 {
		return configured
	}
	if !manual && current == 2 {
		return 2
	}
	if aps <= limits.APs && stations <= limits.Stations {
		return 1
	}
	return 2
}

// The join callback runs before the firmware increments its active count.
// joinedAPs includes that joining AP; the boundary is strictly greater.
func V4ModeAfterJoin(configured, current, joinedAPs int, limits V4AutomaticLimits) int {
	if configured == 0 && current <= 1 && joinedAPs > limits.APs {
		return 2
	}
	return current
}

func V4ModeAfterAssociation(configured, current, stations int, limits V4AutomaticLimits) int {
	if configured == 0 && current <= 1 && stations > limits.Stations {
		return 2
	}
	return current
}

// v4RedistributionRand replays the pinned uClibc type3 generator
// (degree31, separation3) after srand(seed) and 310 warmups. The recurrence,
// uint32 multiplication and table indexing are from _set_rd_info_by_sta.
func v4RedistributionRand(seed uint32) func() uint32 {
	var state [31]uint32
	if seed == 0 {
		seed = 1
	}
	state[0] = seed
	for i := 1; i < len(state); i++ {
		previous := int64(int32(state[i-1]))
		word := uint32((previous%127773)*16807 - (previous/127773)*2836)
		if int32(word) < 0 {
			word += 0x7fffffff
		}
		state[i] = word
	}
	f, r := 3, 0
	next := func() uint32 {
		state[f] += state[r]
		out := state[f] >> 1
		f++
		r++
		if f == 31 {
			f = 0
		}
		if r == 31 {
			r = 0
		}
		return out
	}
	for i := 0; i < 310; i++ {
		next()
	}
	return next
}

var (
	v4Channels2 = [4]int{1, 6, 11, 0}
	v4Channels5 = [8]int{36, 40, 44, 48, 149, 153, 157, 161}
)

// V4RedistributionChannels4 returns the 1.4.4 four path values consumed by a
// demoted automatic controller:
//   - 2.4 GHz,
//   - dual-band 5 GHz,
//   - tri-band 5 GHz_1 (radio 2),
//   - tri-band 5 GHz_2 (radio 3).
//
// The firmware's fourth lookup omits the +4 high-5GHz table offset, so it
// returns only 40/48 for 5GHz_2. This implementation deliberately fixes that
// quirk (v4-144-triband-5g2-rand-offset) and returns the high table's 153/161.
func V4RedistributionChannels4(seed uint32) (ch2, ch5Dual, ch5Low, ch5High int) {
	return V4RedistributionChannels4FromNext(v4RedistributionRand(seed))
}

// V4RedistributionChannels4FromNext decouples the four-index mapping from
// generator construction.
func V4RedistributionChannels4FromNext(next func() uint32) (ch2, ch5Dual, ch5Low, ch5High int) {
	ch2 = v4Channels2[int(next()*10%3)+1]
	ch5Dual = v4Channels5[int(next()*10&7)+1]
	ch5Low = v4Channels5[int(next()*10&3)+1]
	ch5High = v4Channels5[4+int(next()*10&3)+1]
	return
}
