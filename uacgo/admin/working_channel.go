package admin

import (
	"context"

	"uacgo/capwap"
	"uacgo/cweng"
)

// workingChannelValue mirrors the original AC's working-channel bitmap
// (rdmngr_working_channel_set_update @0x73dc94: 0x18 bytes, 192 bits,
// bit `channel` set while at least one enabled RD works on that channel).
// The bitmap is sent to every AP as vendor element 0x66 by
// rdmngr_working_channel_send_by_ap_id @0x73e5c0. On the AP side the
// bitmap is parsed into six BE32 words and published on the local event
// bus as event 0x2c subtype 5 (FUN_00099154); the consumer is inside the
// AP's mapd/steering path, not in dms.
//
// The original maintains the set by reference count on enabled rdmngr
// radio entries: a radio's channel is removed when that radio is disabled
// or its WTP leaves (rdmngr_db_rd_entry_disable /
// _wsta_intelligent_roam_callback_wtp_leave both call
// rdmngr_working_channel_set_update). Therefore use the configured,
// enabled radios of online APs, and fall back to the reported channel for
// auto/ACS radios that have no explicit channel yet. An offline AP must
// not keep its channel in the bitmap unless another online AP uses it.
func workingChannelValue(aps []cweng.APStatus, cfg Config) capwap.PrivApWorkingChannelList {
	var v capwap.PrivApWorkingChannelList
	for _, ap := range aps {
		if !ap.Online {
			continue
		}
		handled := map[uint8]bool{}
		for _, r := range effectiveRadioConfig(cfg, ap).Radios {
			if r.AP != ap.ID {
				continue
			}
			if r.Enabled != nil && !*r.Enabled {
				handled[r.Radio] = true
				continue
			}
			// Channel 0 (and nil) means auto/ACS; use the reported
			// channel below instead of suppressing the fallback.
			if r.Channel == nil || *r.Channel <= 0 {
				continue
			}
			handled[r.Radio] = true
			if ch := *r.Channel; ch < 192 {
				v[ch>>5] |= 1 << uint(ch&31)
			}
		}
		for _, r := range ap.RadioStatus {
			if handled[r.Radio] {
				continue
			}
			ch := int(r.Channel)
			if ch > 0 && ch < 192 {
				v[ch>>5] |= 1 << uint(ch&31)
			}
		}
	}
	return v
}

// syncWorkingChannels mirrors rdmngr_working_channel_set_collect
// (@0x73ddf4): when the set of working channels changes, push the new
// bitmap to every capable AP, not just the AP whose radio changed.
func (m *Manager) syncWorkingChannels(ctx context.Context, cfg Config) {
	m.mu.Lock()
	aps := make([]cweng.APStatus, 0, len(m.known))
	for _, known := range m.known {
		aps = append(aps, known)
	}
	channels := workingChannelValue(aps, cfg)
	if channels == m.lastWorkingChannels {
		m.mu.Unlock()
		return
	}
	m.lastWorkingChannels = channels
	targets := make([]cweng.APStatus, 0, len(aps))
	for _, ap := range aps {
		if ap.Online && ap.HasCapability(25) {
			targets = append(targets, ap)
		}
	}
	m.mu.Unlock()
	value := channels.AssembleValue()
	for _, ap := range targets {
		m.applyPolicy(ctx, ap, "working-channels", channels, []capwap.Element{privateSetting(0x66, value)})
	}
}
