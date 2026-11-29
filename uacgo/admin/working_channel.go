package admin

import (
	"context"
	"encoding/binary"

	"uacgo/capwap"
	"uacgo/cweng"
)

// workingChannelValue mirrors the original AC's working-channel bitmap
// (rdmngr_working_channel_set_update @0x73dc94: 0x18 bytes, 192 bits,
// bit `channel` set while at least one enabled RD works on that channel).
// The bitmap is sent to every AP as vendor element 0x66 by
// rdmngr_working_channel_send_by_ap_id @0x73e5c0, unless the AP advertises
// main capability 25 with sub-capability bit 0; those APs instead receive
// per-WLAN element 0xc0 from uac_wserv_pkt_set_channel_by_ssid_send
// @0x6edfc4 (payload: u8 radio, BE32 length, then 0x1f-byte WLAN records of
// {u8 wlan, BE32 0x1a, u8 9, u8 0x18, 24-byte bitmap}).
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

// supportsChannelBySSID is the capability25 sub-capability bit consumed by
// uac_wserv_send_working_chnl_by_ap_id @0x6debb0. When set, the original
// does not send 0x66; it sends 0xc0 per radio instead.
func supportsChannelBySSID(ap cweng.APStatus) bool {
	return ap.HasCapability(25) && ap.SubCapabilities[25]&1 != 0
}

// perSSIDWorkingChannelElements builds the 0xc0 elements for one AP. The
// original stores a separate 24-byte working-channel set per WLAN
// (wserv_db_get_working_channel_set @0x6d03c0 reads wserv_id*0x730+0x400),
// but this controller has no per-WLAN channel plan: all services share the
// radio working set. Use the same bitmap for every WLAN record, which is
// exactly the data available here, and keep the element layout identical.
func perSSIDWorkingChannelElements(ap cweng.APStatus, cfg Config, bitmap capwap.PrivApWorkingChannelList) []capwap.Element {
	radios := effectiveRadioConfig(cfg, ap).Radios
	els := []capwap.Element{}
	seenRadio := map[uint8]bool{}
	for _, r := range radios {
		if r.AP != ap.ID || seenRadio[r.Radio] {
			continue
		}
		if r.Enabled != nil && !*r.Enabled {
			continue
		}
		seenRadio[r.Radio] = true
		records := [][]byte{}
		for _, s := range cfg.Services {
			if !s.Enabled || s.Deleting || s.WLAN == 0 {
				continue
			}
			if len(s.Radios) > 0 && !containsRadio(s.Radios, r.Radio) {
				continue
			}
			if ok, _ := binding(s, ap.ID, r.Radio); !ok {
				continue
			}
			rec := make([]byte, 31)
			rec[0] = s.WLAN
			binary.BigEndian.PutUint32(rec[1:5], 0x1a)
			rec[5] = 9
			rec[6] = 0x18
			copy(rec[7:], bitmap.AssembleValue())
			records = append(records, rec)
		}
		if len(records) == 0 {
			continue
		}
		payload := make([]byte, 5, 5+31*len(records))
		payload[0] = r.Radio
		binary.BigEndian.PutUint32(payload[1:5], uint32(31*len(records)))
		for _, rec := range records {
			payload = append(payload, rec...)
		}
		els = append(els, privateSetting(0xc0, payload))
	}
	return els
}

func containsRadio(list []uint8, radio uint8) bool {
	for _, r := range list {
		if r == radio {
			return true
		}
	}
	return false
}

// workingChannelElements selects the original element for this AP.
func workingChannelElements(ap cweng.APStatus, cfg Config, bitmap capwap.PrivApWorkingChannelList) (string, []capwap.Element) {
	if supportsChannelBySSID(ap) {
		if els := perSSIDWorkingChannelElements(ap, cfg, bitmap); len(els) > 0 {
			return "working-channels-by-ssid", els
		}
		return "", nil
	}
	return "working-channels", []capwap.Element{privateSetting(0x66, bitmap.AssembleValue())}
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
	for _, ap := range targets {
		item, els := workingChannelElements(ap, cfg, channels)
		if item == "" || len(els) == 0 {
			continue
		}
		m.applyPolicy(ctx, ap, item, channels, els)
	}
}
