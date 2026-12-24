package admin

import (
	"context"
	"encoding/binary"
	"sort"
	"time"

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
// enabled radios of online APs. A live channel report takes precedence over
// requested configuration; before the first report the configured channel
// seeds discovery. An offline AP must
// not keep its channel in the bitmap unless another online AP uses it.
func workingRadioChannels(ap cweng.APStatus, cfg Config) map[uint8]int {
	channels := map[uint8]int{}
	disabled := map[uint8]bool{}
	for _, r := range effectiveRadioConfig(cfg, ap).Radios {
		if r.AP != ap.ID {
			continue
		}
		if r.Enabled != nil && !*r.Enabled {
			disabled[r.Radio] = true
			continue
		}
		if r.Channel == nil || *r.Channel <= 0 {
			continue
		}
		if ch := *r.Channel; ch < 192 {
			channels[r.Radio] = ch
		}
	}
	for _, r := range ap.RadioStatus {
		if disabled[r.Radio] {
			continue
		}
		// V4 callback 485e48 updates the set from realChnl before
		// checking configured-vs-reported channel for common-channel
		// coordination. A driver move must replace the requested channel.
		delete(channels, r.Radio)
		if r.Channel > 0 && r.Channel < 192 {
			channels[r.Radio] = int(r.Channel)
		}
	}
	return channels
}

func workingChannelValue(aps []cweng.APStatus, cfg Config) capwap.PrivApWorkingChannelList {
	var v capwap.PrivApWorkingChannelList
	for _, ap := range aps {
		if !ap.ConfigurationActive() {
			continue
		}
		for _, ch := range workingRadioChannels(ap, cfg) {
			v[ch>>5] |= 1 << uint(ch&31)
		}
	}
	return v
}

// V6 wserv_db_working_channel_set_update@6d0080 counts channels per logical
// service. An AP's local WLAN slot identifies which service receives the set.
func serviceWorkingChannels(aps []cweng.APStatus, cfg Config, assignments WLANAssignments) map[string]capwap.PrivApWorkingChannelList {
	out := map[string]capwap.PrivApWorkingChannelList{}
	for _, ap := range aps {
		if !ap.ConfigurationActive() {
			continue
		}
		for radio, ch := range workingRadioChannels(ap, cfg) {
			for _, s := range cfg.Services {
				if !s.Enabled || s.Deleting || !serviceTargets(s, ap.ID, cfg) || assignments[ap.ID][s.ID][radio] == 0 {
					continue
				}
				if !selectedServiceRadios(s, ap)[radio] || !copiedWLANMatches(s, ap.ID, radio, assignments[ap.ID][s.ID][radio]) {
					continue
				}
				if ok, _ := binding(s, ap.ID, radio); !ok {
					continue
				}
				v := out[s.ID]
				v[ch>>5] |= 1 << uint(ch&31)
				out[s.ID] = v
			}
		}
	}
	return out
}

// supportsChannelBySSID is the capability25 sub-capability bit consumed by
// uac_wserv_send_working_chnl_by_ap_id @0x6debb0. When set, the original
// does not send 0x66; it sends 0xc0 per radio instead.
func supportsChannelBySSID(ap cweng.APStatus) bool {
	return ap.HasCapability(25) && ap.SubCapabilities[25]&1 != 0
}

// perSSIDWorkingChannelElements uses AP-local WLAN assignments and each
// service's own channel set, preserving _uac_wserv_set_channel_by_ssid_pkt_create.
func perSSIDWorkingChannelElements(ap cweng.APStatus, cfg Config, assignments WLANAssignments, sets map[string]capwap.PrivApWorkingChannelList) []capwap.Element {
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
			slot := assignments[ap.ID][s.ID][r.Radio]
			if !s.Enabled || s.Deleting || slot == 0 || !serviceTargets(s, ap.ID, cfg) {
				continue
			}
			if !selectedServiceRadios(s, ap)[r.Radio] || !copiedWLANMatches(s, ap.ID, r.Radio, slot) {
				continue
			}
			if ok, _ := binding(s, ap.ID, r.Radio); !ok {
				continue
			}
			rec := make([]byte, 31)
			rec[0] = slot
			binary.BigEndian.PutUint32(rec[1:5], 0x1a)
			rec[5] = 9
			rec[6] = 0x18
			channels := sets[s.ID]
			copy(rec[7:], channels.AssembleValue())
			records = append(records, rec)
		}
		if len(records) == 0 {
			continue
		}
		sort.Slice(records, func(i, j int) bool { return records[i][0] < records[j][0] })
		payload := make([]byte, 5, 5+31*len(records))
		payload[0] = r.Radio
		binary.BigEndian.PutUint32(payload[1:5], uint32(31*len(records)))
		for _, rec := range records {
			payload = append(payload, rec...)
		}
		els = append(els, privateZeroHeaderSetting(0xc0, payload))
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
func workingChannelElements(ap cweng.APStatus, cfg Config, bitmap capwap.PrivApWorkingChannelList, assignments WLANAssignments, sets map[string]capwap.PrivApWorkingChannelList) (string, []capwap.Element) {
	if supportsChannelBySSID(ap) {
		if els := perSSIDWorkingChannelElements(ap, cfg, assignments, sets); len(els) > 0 {
			return "working-channels-by-ssid", els
		}
		return "", nil
	}
	return "working-channels", []capwap.Element{privateZeroHeaderSetting(0x66, bitmap.AssembleValue())}
}

// queueWorkingChannels snapshots the complete payload under the manager
// lock. Its cache includes local slots/service sets, not just the global bitmap.
func (m *Manager) queueWorkingChannels(ctx context.Context, ap cweng.APStatus) {
	m.queueWorkingChannelsFor(ctx, ap, false)
}

func (m *Manager) queueRoamingWorkingChannels(ctx context.Context, ap cweng.APStatus) bool {
	return m.queueWorkingChannelsFor(ctx, ap, true)
}

func (m *Manager) queueWorkingChannelsFor(ctx context.Context, ap cweng.APStatus, roamingCallback bool) bool {
	if ctx.Err() != nil {
		return false
	}
	if !ap.ConfigurationActive() || !ap.HasCapability(25) || !runtimeControlRecipient(ap) {
		return true // Native address selection has no recipient.
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// The firmware copies the current working set under its DB mutex.
	// A reconciliation worker can resume with an old configuration after
	// a newer RD/WLAN callback has already submitted a bitmap. Read the
	// current configuration together with the live APs and assignments.
	cfg := m.config
	cfg.meshInventory = m.known
	cfg.Services = append([]Service(nil), cfg.Services...)
	now := time.Now()
	for i := range cfg.Services {
		cfg.Services[i].Enabled = cfg.Services[i].Enabled && serviceOptions(cfg.Services[i]).Schedule.active(now)
	}
	aps := make([]cweng.APStatus, 0, len(m.known))
	for _, known := range m.known {
		aps = append(aps, known)
	}
	channels := workingChannelValue(aps, cfg)
	sets := serviceWorkingChannels(aps, cfg, m.assignments)
	item, els := workingChannelElements(ap, cfg, channels, m.assignments, sets)
	if item != "" && len(els) > 0 {
		marker := ap.ID + "/master-working-channels"
		generation := m.masterPolicyGenerations[ap.ID]
		version := configurationKey(m.runtimeMasterSerial[ap.ID], ap.ConnectedAt)
		if roamingCallback {
			if pinned, ok := ctx.Value(masterPolicyGenerationKey{}).(uint64); ok && pinned != generation {
				return false
			}
			if !m.masterPolicyCurrentLocked(ap, generation) {
				return false
			}
			if m.applied[marker] == version {
				flight := m.runtimeControls[marker]
				return flight == nil || flight.Submitted
			}
			// The original master callback sends66/c0 once, independently
			// of background notifications. Ordinary config epochs are not
			// new master events and cannot repeat this callback.
			delete(m.applied, ap.ID+"/"+item)
		}
		submitted := m.queueWorkingChannelPolicyLocked(ctx, ap, item, els)
		if roamingCallback {
			m.applied[marker] = version
			if m.runtimeControls == nil {
				m.runtimeControls = map[string]*runtimeControlSubmission{}
			}
			m.runtimeControls[marker] = &runtimeControlSubmission{AP: ap, Version: version, Submitted: submitted}
		}
		return submitted
	}
	return true
}

// The original uses serv_packet_send(...,0) for 66 and c0. These are
// immediate notifications, not deferred AP configuration or ACK barriers.
// The snapshot, signature reservation and FIFO submission share Manager.mu.
// Otherwise an older RD snapshot can enqueue after a newer channel callback,
// restoring a stale channel set until the next reconciliation tick.
func (m *Manager) queueWorkingChannelPolicyLocked(ctx context.Context, ap cweng.APStatus, item string, els []capwap.Element) bool {
	ctx = m.itemContext(context.WithoutCancel(ctx), item)
	key := ap.ID + "/" + item
	version := configurationKey(els, ap.ConnectedAt)
	current, exists := m.known[ap.ID]
	if !exists || !current.ConfigurationActive() || !current.ConnectedAt.Equal(ap.ConnectedAt) || m.applied[key] == version {
		return false
	}
	// Reserve the signature before queuing: concurrent lifecycle/reconcile
	// callbacks must not enqueue the same notification repeatedly.
	m.applied[key] = version
	if m.runtimeControls == nil {
		m.runtimeControls = map[string]*runtimeControlSubmission{}
	}
	flight := &runtimeControlSubmission{AP: ap, Version: version, Trace: controlWireTrace(els)}
	m.runtimeControls[key] = flight
	m.status[key] = ApplyStatus{AP: ap.ID, Service: item, State: "queued", At: time.Now()}
	m.logControlSubmit(ap, item, flight.Trace)
	var tickets []*cweng.CommandTicket
	var submitErr error
	for _, el := range els {
		ticket, err := m.engine.QueueSendAP(ctx, ap, 7, []capwap.Element{el})
		if err != nil {
			submitErr = err
			break
		}
		tickets = append(tickets, ticket)
	}
	flight.Submitted = submitErr == nil
	go func() {
		err := submitErr
		for _, ticket := range tickets {
			if _, e := ticket.Wait(context.Background()); e != nil && err == nil {
				err = e
			}
		}
		st := ApplyStatus{AP: ap.ID, Service: item, State: "sent", At: time.Now()}
		if err != nil {
			st.State = "failed"
			st.Error = err.Error()
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if current, ok := m.known[ap.ID]; ok && current.ConfigurationActive() && current.ConnectedAt.Equal(ap.ConnectedAt) && m.applied[key] == version && m.runtimeControls[key] == flight {
			m.status[key] = st
		}
		m.event("control.wire_result", "ap_id", ap.ID, "session", ap.ConnectedAt, "kind", item,
			"state", st.State, "error", st.Error, "controls", flight.Trace)
	}()
	return submitErr == nil
}

// Recompute on channel, WTP, service-binding and local-slot changes. Per-AP
// payload signatures suppress unchanged sends, including a consumed failure.
func (m *Manager) syncWorkingChannels(ctx context.Context) {
	m.mu.Lock()
	targets := make([]cweng.APStatus, 0, len(m.known))
	for _, ap := range m.known {
		if ap.ConfigurationActive() && ap.HasCapability(25) {
			targets = append(targets, ap)
		}
	}
	m.mu.Unlock()
	for _, ap := range targets {
		m.queueWorkingChannels(ctx, ap)
	}
}

// Wake the management loop without taking a session lock or waiting for a
// socket write. RD/WTP callbacks can run while the Engine owns that AP lock.
func (m *Manager) wakeWorkingChannels() {
	select {
	case m.workingChannelWake <- struct{}{}:
	default:
	}
}
