package admin

import (
	"context"

	"uacgo/capwap"
	"uacgo/cweng"
)

// workingChannelValue mirrors the original AC's working-channel bitmap
// (rdmngr_working_channel_set_update @0x73dc94: 0x18 bytes, 192 bits,
// bit `channel` set while at least one AP works on that channel). The
// bitmap is sent to every AP as vendor element 0x66 by
// rdmngr_working_channel_send_by_ap_id @0x73e5c0. On the AP side the
// bitmap is parsed into six BE32 words and published on the local event
// bus as event 0x2c subtype 5 (FUN_00099154); the consumer is inside the
// AP's mapd/steering path, not in dms.
func workingChannelValue(aps []cweng.APStatus) capwap.PrivApWorkingChannelList {
	var v capwap.PrivApWorkingChannelList
	for _, ap := range aps {
		// The original bitmap is refcounted from enabled rdmngr radio
		// entries, so a configured channel stays in the bitmap while the AP
		// is temporarily offline. Do not gate on ap.Online.
		for _, r := range ap.RadioStatus {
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
func (m *Manager) syncWorkingChannels(ctx context.Context) {
	m.mu.Lock()
	aps := make([]cweng.APStatus, 0, len(m.known))
	for _, known := range m.known {
		aps = append(aps, known)
	}
	channels := workingChannelValue(aps)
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
