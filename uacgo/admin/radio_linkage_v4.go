package admin

import (
	"strconv"
	"time"
	"uacgo/cweng"
)

// The RRST mask stores APDB flag positions, not RF bandwidth enums.
// V4 @622808 maps RF0/1/2 to bit1/2/0; @61a8fc maps a selected bit back.
func v4LinkageBandwidthAllowed(member cweng.RadioLinkageMember, bandwidth int) bool {
	return bandwidth >= 0 && bandwidth < 6 && hasInt(member.Bandwidths, []int{1, 2, 0, 3, 4, 5}[bandwidth])
}

func v4LinkageMemberFits(r RadioSetting, c cweng.RadioCapability, ap cweng.APStatus, member cweng.RadioLinkageMember) bool {
	channel := nativeRFChannel(r)
	if !linkageStatus(member.StatusMask, linkageEnabled(r)) || !v4LinkageBandwidthAllowed(member, linkageBandwidth(r, c)) || channel == 0 {
		return false
	}
	// Unlike the region leaf, @622920 stops at the first zero slot.
	for _, candidate := range member.Channels {
		if candidate == 0 {
			break
		}
		if candidate == channel {
			return true
		}
	}
	return false
}

// @61a558 marks differences in mode/equal-channel relations but does not
// copy either value. Mutex channel writes and BW compliance do change DB.
// Channel exhaustion keeps the existing channel and still processes BW.
func v4RRSTPeer(source, peer RadioSetting, cap cweng.RadioCapability, member cweng.RadioLinkageMember, equal bool, used *[]int) (RadioSetting, bool) {
	a := defaultRadioAdvanced(cap)
	if peer.Advanced != nil {
		a = *peer.Advanced
	}
	changed := source.Advanced != nil && source.Advanced.Mode != a.Mode
	channel := nativeRFChannel(peer)
	if equal {
		changed = changed || channel != nativeRFChannel(source)
	} else {
		domain := []int{}
		if member.DefaultChannel != nil && *member.DefaultChannel != 0 {
			domain = append(domain, *member.DefaultChannel)
		}
		for _, candidate := range member.Channels {
			if len(domain) == 51 {
				break
			}
			if candidate != 0 && (member.DefaultChannel == nil || candidate != *member.DefaultChannel) {
				domain = append(domain, candidate)
			}
		}
		if !hasInt(domain, channel) || hasInt(*used, channel) {
			for _, candidate := range domain {
				if !hasInt(*used, candidate) {
					channel = candidate
					changed = true
					if len(*used) < 51 {
						*used = append(*used, channel)
					}
					break
				}
			}
		} else if len(*used) < 51 {
			*used = append(*used, channel)
		}
	}
	// Compliance runs even when the old channel was already in the domain.
	// An invalid BW enum or an empty mask is retained, as in the native leaf.
	if a.Bandwidth >= 0 && a.Bandwidth < 6 && !v4LinkageBandwidthAllowed(member, a.Bandwidth) {
		for bit := 5; bit >= 0; bit-- {
			if hasInt(member.Bandwidths, bit) {
				a.Bandwidth = []int{2, 0, 1, 3, 4, 5}[bit]
				changed = true
				break
			}
		}
	}
	if channel != nativeRFChannel(peer) {
		peer.Channel = new(max(0, channel))
		setNativeRFChannel(&peer, channel)
	}
	peer.Advanced = &a
	return peer, changed
}

// A native change flag may request a peer DB callback and RF submission even
// when the record bytes remain equal. Consume this once; it is not policy.
func (m *Manager) publishLinkedRFEditsLocked(edits map[radioSlot]bool) {
	for slot := range edits {
		ap, ok := m.known[slot.AP]
		if !ok {
			continue
		}
		m.supersedeRadioMasterLocked(ap, slot.Radio)
		delete(m.radioFlights, slot)
		key := slot.AP + "/radio:" + strconv.Itoa(int(slot.Radio))
		delete(m.applied, key)
		setting, _ := linkageRadioState(m.config, ap, slot.Radio)
		if !linkageEnabled(setting) {
			// @6276a8: a disabled peer receives only DB/callback2, no OFF.
			setting.Frequency = nil
			m.applied[key] = configurationKey(setting, ap.ConnectedAt)
			m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(slot.Radio)), State: "skipped", Reason: "射频已关闭，联动仅更新配置", At: time.Now()}
		}
	}
	if len(edits) != 0 {
		m.wakeConfiguration()
	}
}
