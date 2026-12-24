package admin

import (
	"fmt"
	"sort"
	"uacgo/cweng"
)

func linkageRadioState(cfg Config, ap cweng.APStatus, id uint8) (RadioSetting, cweng.RadioCapability) {
	var cap cweng.RadioCapability
	for _, c := range ap.Capabilities {
		if c.RadioID == id {
			cap = c
		}
	}
	r := defaultAPRadio(ap, cap)
	r.Radio = id
	for _, v := range effectiveRadioConfig(cfg, ap).Radios {
		if v.AP == ap.ID && v.Radio == id {
			r = v
			break
		}
	}
	return r, cap
}
func linkageChannel(r RadioSetting, ap cweng.APStatus) int {
	if r.Channel != nil {
		return *r.Channel
	}

	return 0
}
func linkageBandwidth(r RadioSetting, c cweng.RadioCapability) int {
	if r.Advanced != nil {
		return r.Advanced.Bandwidth
	}
	return defaultRadioAdvanced(c).Bandwidth
}
func linkageEnabled(r RadioSetting) bool { return r.Enabled == nil || *r.Enabled }
func linkageStatus(mask uint32, on bool) bool {
	if on {
		return mask&1 != 0
	}
	return mask&2 != 0
}
func linkageRegion(cfg Config, ap cweng.APStatus) int {
	o, _ := effectiveAPOptions(cfg, ap)
	if o.RegionCode != nil && *o.RegionCode != 255 {
		return int(*o.RegionCode)
	}
	return 0
}
func linkageRowActive(row cweng.RadioLinkageRow, p *cweng.RadioLinkage, region int) bool {
	return row.TableMask&(1<<p.TableID) != 0 && row.FeatureMask&1 != 0 && (len(row.Regions) == 0 || hasInt(row.Regions, region))
}
func linkageMemberFits(r RadioSetting, c cweng.RadioCapability, ap cweng.APStatus, member cweng.RadioLinkageMember) bool {
	return linkageStatus(member.StatusMask, linkageEnabled(r)) && linkageBandwidthAllowed(member, linkageBandwidth(r, c)) && hasInt(member.Channels, linkageChannel(r, ap))
}
func putLinkedRadio(cfg *Config, r RadioSetting) {
	for i, v := range cfg.Radios {
		if v.AP == r.AP && v.Radio == r.Radio {
			cfg.Radios[i] = r
			return
		}
	}
	cfg.Radios = append(cfg.Radios, r)
}

// planRadioLinkage follows rdmngr_db_rrst_matched_row_search_strategy
// @73abf0 and _uac_rdmngr_linked_modify @714b9c. Rows are ordered policy,
// not candidates in a minimum-change optimization. Radio enable state is never
// changed by the peer-radio strategy.
func planRadioLinkage(cfg *Config, ap cweng.APStatus, edited uint8) error {
	return planRadioLinkageWithPolicy(cfg, ap, edited)
}

func planRadioLinkageWithPolicy(cfg *Config, ap cweng.APStatus, edited uint8) error {
	p := ap.RadioLinkage
	if p == nil || len(p.Rows) == 0 {
		return nil
	}
	source, sourceCap := linkageRadioState(*cfg, ap, edited)
	memberFits := v4LinkageMemberFits
	var candidates []cweng.RadioLinkageRow
	for _, row := range p.Rows {
		if !linkageRowActive(row, p, linkageRegion(*cfg, ap)) {
			continue
		}
		for _, member := range row.Radios {
			if member.Radio == edited && memberFits(source, sourceCap, ap, member) {
				candidates = append(candidates, row)
				break
			}
		}
	}
	// The source routine returns index -1 (no peer changes) for no match.
	// Per-radio channel/bandwidth normalization is a separate operation.
	if len(candidates) == 0 {
		return nil
	}
	peers := []cweng.RadioCapability{}
	for _, capability := range ap.Capabilities {
		if capability.Band == sourceCap.Band {
			peers = append(peers, capability)
		}
	}
	sort.SliceStable(peers, func(i, j int) bool { return peers[i].RadioID < peers[j].RadioID })
	// pre_match @73aa14 retains its failed flag between rows. Only the first
	// candidate can make the full no-change test succeed; singleton rows can
	// still short circuit later. Preserve this observable V6 behavior.
	noChange := true
	for _, row := range candidates {
		if len(row.Radios) == 1 {
			return nil
		}
		for _, cap := range peers {
			if cap.RadioID == edited {
				continue
			}
			peer, _ := linkageRadioState(*cfg, ap, cap.RadioID)
			for _, member := range row.Radios {
				modeDiffers := source.Advanced != nil && peer.Advanced != nil && source.Advanced.Mode != peer.Advanced.Mode
				if member.Radio == cap.RadioID && (!memberFits(peer, cap, ap, member) || member.EqualChannel || modeDiffers) {
					noChange = false
					break
				}
			}
			if !noChange {
				break
			}
		}
		if noChange {
			return nil
		}
	}
	var selected *cweng.RadioLinkageRow
	for i := range candidates {
		fits := true
		for _, cap := range peers {
			if cap.RadioID == edited {
				continue
			}
			peer, _ := linkageRadioState(*cfg, ap, cap.RadioID)
			for _, member := range candidates[i].Radios {
				if member.Radio == cap.RadioID && !linkageStatus(member.StatusMask, linkageEnabled(peer)) {
					fits = false
					break
				}
			}
			if !fits {
				break
			}
		}
		if fits {
			selected = &candidates[i]
			break
		}
	}
	if selected == nil {
		return nil
	}
	equal := false
	for _, member := range selected.Radios {
		if member.Radio == edited {
			equal = member.EqualChannel
			break
		}
	}
	used := []int{nativeRFChannel(source)}
	next := *cfg
	next.Radios = append([]RadioSetting{}, cfg.Radios...)
	for _, cap := range peers {
		if cap.RadioID == edited {
			continue
		}
		for _, member := range selected.Radios {
			if member.Radio != cap.RadioID {
				continue
			}
			peer, _ := linkageRadioState(next, ap, cap.RadioID)
			{
				linked, changed := v4RRSTPeer(source, peer, cap, member, equal, &used)
				if changed {
					putLinkedRadio(&next, linked)
					if next.linkedRFEdits == nil {
						next.linkedRFEdits = map[radioSlot]bool{}
					} else {
						next.linkedRFEdits = cloneMap(next.linkedRFEdits)
					}
					next.linkedRFEdits[radioSlot{ap.ID, cap.RadioID}] = true
					next.regionRFEdits = cloneMap(next.regionRFEdits)
					if next.regionRFEdits == nil {
						next.regionRFEdits = map[radioSlot]regionRFEdit{}
					}
					next.regionRFEdits[radioSlot{ap.ID, cap.RadioID}] = regionRFEdit{Common: true}
				}
				continue
			}
		}
	}
	*cfg = next
	return nil
}

func linkageBandwidthAllowed(member cweng.RadioLinkageMember, bw int) bool {
	return bw >= 0 && bw < 6 && hasInt(member.Bandwidths, bw)
}

// V4 _uac_rdmngr_check_rd_chnl@6294a4 compares the channel returned by
// the region leaf, ignoring that leaf's BW output. A failed leaf query is
// accepted. This validator must not run the V6 control-default normalizer.
func validateV4RRSTChannel(r RadioSetting, ap cweng.APStatus, region uint8) error {
	channel := nativeRFChannel(r)
	target, _, ok := regionRadioTarget(ap, r.Radio, region, channel)
	if ok && target != channel {
		return fmt.Errorf("射频 %d 的信道 %d 不符合 AP 当前区域的 RRST 限制", r.Radio, channel)
	}
	return nil
}
