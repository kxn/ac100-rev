package admin

import (
	"context"
	"fmt"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// Native high nibble records the last constructed operation (1 ADD, 2 DEL),
// low nibble the pending operation (1 ADD, 2 DEL, 3 DEL then ADD). In-flight
// packet bytes remain immutable; later DB events update only pending work.
type wlanPacketState struct {
	Connection      time.Time
	Waiting         bool
	MulticastDirty  bool // native WLAN md5_type tail, independent of checksum capability
	MulticastMaster bool
	LastSend        bool // native checksum callback yields its producer once (return3)
	RRM             bool // native AP is_rrm during RF submission, independent of the business job
	Slots           map[[2]uint8]*wlanPacketSlot
	Stream          *wlanPacketFlight
}
type wlanPacketSlot struct {
	Operation                           uint8
	Intent                              bool
	Kind                                uint8
	Service, Version, Completed, Failed string
	Rejection                           string
	Flight                              *wlanPacketFlight
	Command                             *Service
}
type wlanPacketFlight struct {
	Done     chan struct{}
	Error    error
	Pending  *wlanPacketReceipt
	Receipts map[[2]uint8]wlanPacketReceipt
}

type wlanPacketReceipt struct {
	Key                  [2]uint8
	Service, Version     string
	Kind                 uint8
	Generation, Revision uint64
	Rejection            string
}

func (m *Manager) wlanPacketStateLocked(ap cweng.APStatus) *wlanPacketState {
	if m.wlanPackets == nil {
		m.wlanPackets = map[string]*wlanPacketState{}
	}
	s := m.wlanPackets[ap.ID]
	if s == nil || !s.Connection.Equal(ap.ConnectedAt) {
		s = &wlanPacketState{Connection: ap.ConnectedAt, Slots: map[[2]uint8]*wlanPacketSlot{}, MulticastMaster: true}
		m.wlanPackets[ap.ID] = s
	}
	return s
}

// _uac_wserv_rd_disable/enable run after RF queue acceptance, before its ACK.
// Disable cancels the RD's unconstructed WLAN work without dropping bindings;
// enable republishes bound ADDs. Their checksum callback sets last_send, which
// makes the producer repost itself once before resuming its matrix scan.
func (m *Manager) radioWLANCallback(ctx context.Context, ap cweng.APStatus, radio uint8, enabled bool) {
	m.mu.Lock()
	flight, ticket := m.radioWLANCallbackLocked(ctx, ap, radio, enabled)
	m.mu.Unlock()
	if ticket != nil {
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, flight, err) })
	}
}

func (m *Manager) radioWLANCallbackLocked(ctx context.Context, ap cweng.APStatus, radio uint8, enabled bool) (*wlanPacketFlight, *cweng.CommandTicket) {
	_, generation, current := m.masterPolicyContextLocked(ctx, ap)
	if !current || !m.masterPolicyCurrentLocked(ap, generation) {
		return nil, nil
	}
	state := m.wlanPacketStateLocked(ap)
	if !enabled {
		for key, slot := range state.Slots {
			if key[0] == radio {
				slot.Kind, slot.Operation = 0x20, 2
				slot.Intent, slot.Command = false, nil
				slot.Completed, slot.Failed, slot.Rejection = "", "", ""
			}
		}
	} else {
		cfg := effectiveRadioConfig(m.config, ap)
		for _, service := range cfg.Services {
			slot := m.assignments[ap.ID][service.ID][radio]
			service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
			bound, vlan := binding(service, ap.ID, radio)
			if slot == 0 || radioDisabled(cfg, ap.ID, radio) || service.Deleting || !bound || !selectedServiceRadios(service, ap)[radio] || !serviceTargets(service, ap.ID, cfg) || !service.Enabled && !ap.HasCapability(63) {
				continue
			}
			command := service
			options := serviceOptions(service)
			options.VLAN = vlan
			command.WLAN, command.Options = slot, &options
			if old := state.Slots[[2]uint8{radio, slot}]; old != nil {
				old.Intent = false // A fresh RD-enable event is an ADD even at the same version.
			}
			m.queueWLANCommandLocked(ap, command, radio, slot, serviceVersion(service, ap, cfg), 1)
			delete(m.applied, ap.ID+"/"+service.ID)
		}
	}
	return m.startWLANRadioChecksumLocked(ctx, ap)
}

// _uac_wserv_checksum_cb@5d9738 is shared by RD on/off and RRM-end.
// mu held; registration of the completion observer belongs outside this lock.
func (m *Manager) startWLANRadioChecksumLocked(ctx context.Context, ap cweng.APStatus) (*wlanPacketFlight, *cweng.CommandTicket) {
	state := m.wlanPacketStateLocked(ap)
	m.replaceActiveChecksumSourceLocked(ap.ID)
	wasWaiting := state.Waiting
	state.Waiting = true
	flight, ticket, err := m.startWLANStreamLocked(ctx, ap)
	if err != nil {
		state.Waiting = wasWaiting
		m.event("wlan.radio_checksum_submission_failed", "ap_id", ap.ID, "error", err.Error())
		return nil, nil
	}
	m.requestWLANChecksumTimerLocked(ap)
	state.LastSend, state.MulticastDirty = true, true
	return flight, ticket
}

func (m *Manager) queueWLANIntentLocked(ap cweng.APStatus, sid, version string, radio, slot, operation uint8) *wlanPacketSlot {
	s := m.wlanPacketStateLocked(ap)
	key := [2]uint8{radio, slot}
	p := s.Slots[key]
	if p == nil {
		p = &wlanPacketSlot{}
		s.Slots[key] = p
	}
	if p.Service == sid && p.Version == version && p.Operation == operation && p.Intent && p.Failed != version {
		return p
	}
	high := p.Kind & 0xf0
	if !s.Waiting {
		p.Kind = high | operation
	} else if high == 0x10 {
		if operation == 1 {
			p.Kind = 0x13
		} else {
			p.Kind = 0x12
		}
	} else if operation == 1 {
		p.Kind = high | 1
	} else {
		p.Kind = high // DELETE cancels an ADD that has not been constructed.
	}
	s.Waiting = true
	s.MulticastDirty = true
	p.Service, p.Version, p.Failed = sid, version, ""
	p.Intent = true
	p.Operation = operation
	p.Completed = ""
	p.Rejection = ""
	p.Command = nil
	if s.Stream != nil {
		p.Flight = s.Stream
	}
	if p.Kind&15 == 0 && p.Flight == nil {
		p.Completed = version
	}
	return p
}

// Collect DB edits while a previous packet is awaiting ACK, rather than
// discovering the new operation only after the old reconciliation returns.
func (m *Manager) collectWLANPacketChangesLocked(previous, next Config) {
	for id, state := range m.wlanPackets {
		ap, ok := m.known[id]
		if !ok || !state.Connection.Equal(ap.ConnectedAt) {
			continue
		}
		before, after := effectiveRadioConfig(previous, ap), effectiveRadioConfig(next, ap)
		for sid, radios := range m.assignments[id] {
			old, had := serviceByID(before, sid)
			service, exists := serviceByID(after, sid)
			old.Enabled = old.Enabled && serviceOptions(old).Schedule.active(time.Now())
			service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
			version := serviceVersion(service, ap, after)
			if had && exists && serviceVersion(old, ap, before) == version {
				continue
			}
			selected := selectedServiceRadios(service, ap)
			for radio, slot := range radios {
				if radioDisabled(after, id, radio) {
					continue
				}
				bound, _ := binding(service, id, radio)
				wanted := requestedWLAN(service, id, radio)
				add := exists && !service.Deleting && (service.Enabled || ap.HasCapability(63)) && serviceTargets(service, id, after) && bound && selected[radio] && (wanted == 0 || wanted == slot)
				operation := uint8(2)
				if add {
					operation = 1
				}
				m.queueWLANIntentLocked(ap, sid, version, radio, slot, operation)
			}
		}
	}
}

func (m *Manager) wlanServicePendingLocked(ap, sid string) bool {
	state := m.wlanPackets[ap]
	if state == nil {
		return false
	}
	for _, p := range state.Slots {
		if p.Service == sid && (p.Flight != nil || p.Kind&15 != 0 && p.Failed != p.Version) {
			return true
		}
	}
	return false
}

func (m *Manager) wlanServiceReadyLocked(ap cweng.APStatus, sid, version string) bool {
	state := m.wlanPackets[ap.ID]
	if state == nil || !state.Connection.Equal(ap.ConnectedAt) {
		return false
	}
	found := false
	for _, p := range state.Slots {
		if p.Service != sid {
			continue
		}
		found = true
		if !p.Intent || p.Flight != nil || p.Kind&15 != 0 || p.Completed != version {
			return false
		}
	}
	cfg := effectiveRadioConfig(m.config, ap)
	// A partially prepared disabled service can have no packet row for its
	// second binding yet. Cached completions alone must not acknowledge it.
	for radio, slot := range m.assignments[ap.ID][sid] {
		if radioDisabled(cfg, ap.ID, radio) {
			continue
		}
		p := state.Slots[[2]uint8{radio, slot}]
		if p == nil || p.Service != sid || !p.Intent || p.Flight != nil || p.Kind&15 != 0 || p.Completed != version {
			return false
		}
	}
	if service, ok := serviceByID(cfg, sid); ok && service.Enabled && !service.Deleting && serviceOptions(service).Schedule.active(time.Now()) && serviceTargets(service, ap.ID, cfg) {
		selected := selectedServiceRadios(service, ap)
		for _, capability := range ap.Capabilities {
			radio := capability.RadioID
			bound, _ := binding(service, ap.ID, radio)
			if !bound || !selected[radio] || radioDisabled(cfg, ap.ID, radio) {
				continue
			}
			slot := m.assignments[ap.ID][sid][radio]
			requested := requestedWLAN(service, ap.ID, radio)
			if slot == 0 || requested != 0 && slot != requested {
				return false
			}
			pending := state.Slots[[2]uint8{radio, slot}]
			if pending == nil || pending.Service != sid || !pending.Intent || pending.Flight != nil || pending.Kind&15 != 0 || pending.Completed != version {
				return false
			}
		}
	}
	return found
}

// Native completion of the configured matrix is separate from the response
// value. Keep a rejection visible without inventing an ACK-driven DB retry.
func (m *Manager) wlanServiceResultLocked(ap cweng.APStatus, sid, version string) ApplyStatus {
	result := ApplyStatus{AP: ap.ID, Service: sid, State: "acknowledged", At: time.Now()}
	state := m.wlanPackets[ap.ID]
	if state == nil {
		return result
	}
	var first [2]uint8
	for key, p := range state.Slots {
		if p.Service != sid || p.Completed != version || p.Rejection == "" {
			continue
		}
		if result.State != "rejected" || key[0] < first[0] || key[0] == first[0] && key[1] < first[1] {
			first = key
			result.State, result.Error = "rejected", fmt.Sprintf("radio %d WLAN %d: %s", key[0], key[1], p.Rejection)
		}
	}
	return result
}

// One accepted native user-defined producer owns the AP's whole pending
// matrix. Receipts record completed groups, including negative responses;
// a transport error in a later slot cannot undo earlier completed groups.
func (m *Manager) finishWLANPacket(ap cweng.APStatus, flight *wlanPacketFlight, err error) {
	m.mu.Lock()
	flight.Error = err
	state := m.wlanPackets[ap.ID]
	if state != nil && state.Connection.Equal(ap.ConnectedAt) && state.Stream == flight {
		if (err == nil || cweng.IsCommandRejection(err)) && flight.Pending != nil {
			flight.Receipts[flight.Pending.Key] = *flight.Pending
			flight.Pending = nil
		}
		for key, p := range state.Slots {
			if p.Flight != flight {
				continue
			}
			p.Flight = nil
			receipt, acknowledged := flight.Receipts[key]
			if err != nil && flight.Pending != nil && flight.Pending.Key == key {
				p.Failed = flight.Pending.Version
			}
			if p.Intent && p.Kind&15 == 0 && ((acknowledged && receipt.Version == p.Version && receipt.Service == p.Service) || !acknowledged && err == nil) {
				p.Completed = p.Version
				p.Rejection = receipt.Rejection
			}
			if acknowledged && (receipt.Kind == 2 || receipt.Kind == 0) && m.masterPolicyCurrentLocked(ap, receipt.Generation) && m.batchRevision[ap.ID] == receipt.Revision && !m.slotAssignedLocked(ap.ID, key[0], key[1]) {
				m.noteWLANDeleteLocked(ap.ID, key[0], key[1])
			}
		}
		state.Stream = nil
		m.drainWLANPacketStateLocked(ap)
		cfg := effectiveRadioConfig(m.config, ap)
		for _, service := range cfg.Services {
			if !m.masterPolicyCurrentLocked(ap, m.masterPolicyGenerations[ap.ID]) {
				break
			}
			service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
			version := serviceVersion(service, ap, cfg)
			if m.wlanServiceReadyLocked(ap, service.ID, version) {
				m.applied[ap.ID+"/"+service.ID] = version
				m.status[ap.ID+"/"+service.ID] = m.wlanServiceResultLocked(ap, service.ID, version)
			}
		}
	}
	var next *wlanPacketFlight
	var ticket *cweng.CommandTicket
	if (err == nil || cweng.IsCommandRejection(err)) && state != nil && m.wlanPackets[ap.ID] == state && state.Connection.Equal(ap.ConnectedAt) {
		if _, pending := nextWLANPacketSlot(state); pending != nil {
			next, ticket, _ = m.startWLANStreamLocked(context.Background(), ap)
		}
	}
	m.mu.Unlock()
	if ticket != nil {
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, next, err) })
	}
	close(flight.Done)
	m.wakeConfiguration()
}

func wlanCommandOperation(ap cweng.APStatus, command, policy Service, cfg Config, radio uint8) uint8 {
	bound, _ := binding(policy, ap.ID, radio)
	if command.Enabled || ap.HasCapability(63) && !policy.Deleting && bound && selectedServiceRadios(policy, ap)[radio] && serviceTargets(policy, ap.ID, cfg) {
		return 1
	}
	return 2
}

// Do not replace a newer DB producer with a reconciler's older snapshot.
func (m *Manager) queueWLANCommandLocked(ap cweng.APStatus, command Service, radio, slot uint8, version string, operation uint8) *wlanPacketSlot {
	state := m.wlanPacketStateLocked(ap)
	p := state.Slots[[2]uint8{radio, slot}]
	keep := false
	if p != nil && p.Intent && (p.Service != command.ID || p.Version != version) {
		latest := effectiveRadioConfig(m.config, ap)
		if service, ok := serviceByID(latest, p.Service); ok {
			service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
			keep = serviceVersion(service, ap, latest) == p.Version
		} else {
			keep = p.Command == nil && p.Operation == 2 && p.Kind&15 != 1 && p.Service == command.ID
		}
	}
	if !keep {
		if p != nil && p.Service == command.ID && p.Version == version && p.Command != nil && p.Command.Enabled != command.Enabled {
			p.Intent = false
		}
		p = m.queueWLANIntentLocked(ap, command.ID, version, radio, slot, operation)
	}
	if p.Service == command.ID && p.Version == version {
		copy := command
		p.Command = &copy
	}
	return p
}

func (m *Manager) requestWLANIntent(ctx context.Context, ap cweng.APStatus, generation uint64, command Service, radio, slot uint8, version string, operation uint8) error {
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return fmt.Errorf("AP master callback superseded")
	}
	m.queueWLANCommandLocked(ap, command, radio, slot, version, operation)
	flight, ticket, err := m.startWLANStreamLocked(ctx, ap)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if ticket != nil {
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, flight, err) })
	}
	return waitWLANStream(ctx, flight)
}

func waitWLANStream(ctx context.Context, flight *wlanPacketFlight) error {
	if flight == nil {
		return nil
	}
	select {
	case <-flight.Done:
		return flight.Error
	case <-ctx.Done():
		return ctx.Err()
	}
}

// _packet_next_cur_id_update scans forward from the current cursor, and
// ADD/DELETE callbacks rewind it when they touch an earlier pending slot.
// Selecting the smallest live pending key reproduces both operations.
func nextWLANPacketSlot(state *wlanPacketState) ([2]uint8, *wlanPacketSlot) {
	var key [2]uint8
	var next *wlanPacketSlot
	for k, p := range state.Slots {
		if !p.Intent || p.Kind&15 == 0 || p.Failed == p.Version {
			continue
		}
		if next == nil || k[0] < key[0] || k[0] == key[0] && k[1] < key[1] {
			key, next = k, p
		}
	}
	return key, next
}

// mu held; QueueBuildAP cannot invoke the builder synchronously. All accepted
// work and subsequent slot rewinds outlive an observer's waiting deadline.
func (m *Manager) startWLANStreamLocked(ctx context.Context, ap cweng.APStatus) (*wlanPacketFlight, *cweng.CommandTicket, error) {
	state := m.wlanPacketStateLocked(ap)
	if state.Stream != nil {
		return state.Stream, nil, nil
	}
	if _, p := nextWLANPacketSlot(state); p == nil && !state.Waiting {
		m.drainWLANPacketStateLocked(ap)
		return nil, nil, nil
	}
	flight := &wlanPacketFlight{Done: make(chan struct{}), Receipts: map[[2]uint8]wlanPacketReceipt{}}
	ticket, err := m.engine.QueueBuildAP(ctx, ap, func() ([]cweng.CommandRequest, bool, error) { return m.buildWLANStream(ap, state, flight) })
	if err != nil {
		for _, p := range state.Slots {
			if p.Intent && p.Kind&15 != 0 {
				p.Failed = p.Version
				p.Intent = false
				p.Kind &= 0xf0
			}
		}
		state.Waiting = false
		return nil, nil, err
	}
	state.Stream = flight
	for _, p := range state.Slots {
		if p.Intent && p.Kind&15 != 0 {
			p.Flight = flight
		}
	}
	return flight, ticket, nil
}

func (m *Manager) buildWLANStream(ap cweng.APStatus, state *wlanPacketState, flight *wlanPacketFlight) ([]cweng.CommandRequest, bool, error) {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	m.mu.Lock()
	// A resumed callback follows the previous group's actual responses,
	// including negative ACKs; transport failures never resume the producer.
	if flight.Pending != nil {
		flight.Receipts[flight.Pending.Key] = *flight.Pending
		flight.Pending = nil
	}
	current, known := m.known[ap.ID]
	if m.wlanPackets[ap.ID] != state || state.Stream != flight || !state.Connection.Equal(ap.ConnectedAt) || known && (!current.ConnectedAt.Equal(ap.ConnectedAt) || !current.ConfigurationActive()) {
		m.mu.Unlock()
		return nil, false, fmt.Errorf("AP WLAN producer superseded")
	}
	if state.LastSend {
		state.LastSend = false
		m.mu.Unlock()
		return nil, true, nil
	}
	for {
		key, p := nextWLANPacketSlot(state)
		if p == nil {
			state.Waiting = false
			if state.MulticastDirty {
				m.queueWLANMulticastSwitchesLocked(ap)
				state.MulticastDirty = false
			}
			delivery := m.wlanChecksumDrainLocked(ap)
			m.mu.Unlock()
			m.observeChecksumDelivery(delivery)
			return nil, false, nil
		}
		radio, slot := key[0], key[1]
		kind := p.Kind & 15
		p.Flight = flight
		owner := ""
		for sid, radios := range m.assignments[ap.ID] {
			if radios[radio] == slot {
				owner = sid
				break
			}
		}
		if owner != p.Service && (owner != "" || kind == 1) {
			p.Kind &= 0xf0
			continue
		}
		wire := Service{ID: p.Service, WLAN: slot}
		if p.Command != nil {
			wire = *p.Command
		} else {
			cfg := effectiveRadioConfig(m.config, ap)
			service, exists := serviceByID(cfg, p.Service)
			if !exists && kind == 1 {
				p.Kind = 0
				continue
			}
			if exists {
				wire = service
				wire.Enabled = wire.Enabled && serviceOptions(wire).Schedule.active(time.Now())
				_, vlan := binding(wire, ap.ID, radio)
				o := serviceOptions(wire)
				o.VLAN = vlan
				wire.Options = &o
			}
		}
		wire.WLAN = slot
		if kind != 1 {
			wire.Enabled = false
		}
		receipt := wlanPacketReceipt{Key: key, Service: p.Service, Version: p.Version, Kind: kind, Generation: m.masterPolicyGenerations[ap.ID], Revision: m.batchRevision[ap.ID]}
		elements := advancedWLANElements(Service{WLAN: slot}, radio, ap)
		if kind == 1 {
			elements = wlanAddElements(wire, radio, ap)
		}
		packets := []cweng.CommandRequest{{Type: capwap.MsgIe1, Elements: elements}}
		if kind == 1 {
			for _, el := range wlanAddExtraElements(wire, radio, ap) {
				packets = append(packets, cweng.CommandRequest{Type: 7, Elements: []capwap.Element{el}})
			}
		}
		if kind == 1 {
			p.Kind = 0x10
		} else if kind == 3 {
			p.Kind = 0x21
		} else {
			p.Kind = 0x20
		}
		flight.Pending = &receipt
		for i := range packets {
			packets[i].OnComplete = func(_ cweng.CommandResult, err error) {
				if !cweng.IsCommandRejection(err) {
					return
				}
				m.mu.Lock()
				defer m.mu.Unlock()
				if flight.Pending == &receipt {
					receipt.Rejection = err.Error()
				}
			}
		}
		if kind != 1 {
			if err := m.activateWLANDeleteChecksumLocked(ap, receipt.Generation); err != nil {
				m.mu.Unlock()
				return nil, false, err
			}
		}
		m.mu.Unlock()
		if !wire.Enabled {
			m.observeLocationDisabled(ap, radio, slot, time.Now())
		}
		return packets, true, nil
	}
}

func (m *Manager) drainWLANPacketStateLocked(ap cweng.APStatus) {
	state := m.wlanPackets[ap.ID]
	if state == nil || !state.Connection.Equal(ap.ConnectedAt) || state.Stream != nil {
		return
	}
	for _, p := range state.Slots {
		if p.Flight != nil || p.Intent && p.Kind&15 != 0 && p.Failed != p.Version {
			return
		}
	}
	state.Waiting = false
}

// uac_wservice_ap_enter_run@5dd9fc selects type_init_cb@5d906c
// when the AP checksum already matches: initialize last-ADD state without
// emitting ADD packets. A mismatching master uses the ordinary ADD producer.
func (m *Manager) initializeConfigurationMaster(ap cweng.APStatus, changed bool) {
	if changed {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, known := m.known[ap.ID]
	if !known || !current.ConnectedAt.Equal(ap.ConnectedAt) {
		return
	}
	state := m.wlanPacketStateLocked(ap)
	// An independently queued DB producer remains authoritative.
	for _, p := range state.Slots {
		if p.Flight != nil || p.Kind&15 != 0 {
			return
		}
	}
	cfg := effectiveRadioConfig(m.config, ap)
	// rdmngr_multilink_callback_rdmngr_add@616a80: unchanged master
	// updates RD state locally (616ca0), bypassing rdmngr_wtp_pkt_send.
	// Remember the same configuration so the polling reconciler does not
	// manufacture an RF write and invalidate the matching WLAN state.
	for _, radio := range cfg.Radios {
		if radio.AP != ap.ID {
			continue
		}
		radio.Frequency = nil
		key := fmt.Sprintf("%s/radio:%d", ap.ID, radio.Radio)
		m.applied[key] = configurationKey(radio, ap.ConnectedAt)
		m.status[key] = ApplyStatus{AP: ap.ID, Service: fmt.Sprintf("radio:%d", radio.Radio), State: "acknowledged", At: time.Now()}
	}
	if cfg.Rates != nil && serviceTargets(Service{APs: cfg.Rates.APs, Groups: cfg.Rates.Groups}, ap.ID, cfg) || m.policyOwners[ap.ID]["rates"] {
		m.applied[ap.ID+"/rates"] = configurationKey(effectiveRatePolicy(cfg, ap), ap.ConnectedAt)
		m.status[ap.ID+"/rates"] = ApplyStatus{AP: ap.ID, Service: "rates", State: "acknowledged", At: time.Now()}
	}
	for _, service := range cfg.Services {
		service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
		if service.Deleting || !serviceTargets(service, ap.ID, cfg) {
			continue
		}
		version := serviceVersion(service, ap, cfg)
		// Native matching-checksum type_init skips disabled services; it
		// neither emits DELETE nor initializes their last-ADD nibble.
		if !service.Enabled && !ap.HasCapability(63) {
			m.applied[ap.ID+"/"+service.ID] = version
			m.status[ap.ID+"/"+service.ID] = ApplyStatus{AP: ap.ID, Service: service.ID, State: "acknowledged", At: time.Now()}
			continue
		}
		seedFailed := false
		selected := selectedServiceRadios(service, ap)
		found := false
		for _, capability := range ap.Capabilities {
			radio := capability.RadioID
			bound, _ := binding(service, ap.ID, radio)
			if !bound || !selected[radio] || radioDisabled(cfg, ap.ID, radio) {
				continue
			}
			slot := m.assignments[ap.ID][service.ID][radio]
			if slot == 0 {
				slot = requestedWLAN(service, ap.ID, radio)
			}
			if slot == 0 {
				continue
			}
			if m.assignments[ap.ID][service.ID][radio] == 0 {
				if _, err := m.allocateRequestedLocked(ap.ID, service.ID, radio, capability.MaxSSID, slot); err != nil {
					seedFailed = true
					m.event("wlan.matching_master_binding_failed", "ap_id", ap.ID, "service_id", service.ID, "error", err.Error())
					continue
				}
			}
			if !m.owned[ap.ID][slot][radio] {
				if err := m.stageWLANLocked(ap.ID, service.ID, radio, slot, true); err != nil {
					seedFailed = true
					m.event("wlan.matching_master_ownership_failed", "ap_id", ap.ID, "service_id", service.ID, "error", err.Error())
					continue
				}
			}
			kind := uint8(0x10)
			if !service.Enabled {
				kind = 0
				if old := state.Slots[[2]uint8{radio, slot}]; old != nil {
					kind = old.Kind & 0xf0
				}
			}
			state.Slots[[2]uint8{radio, slot}] = &wlanPacketSlot{Operation: 1, Intent: true, Kind: kind, Service: service.ID, Version: version, Completed: version}
			found = true
		}
		if !seedFailed && (!service.Enabled || found && m.wlanServiceReadyLocked(ap, service.ID, version)) {
			m.applied[ap.ID+"/"+service.ID] = version
			m.status[ap.ID+"/"+service.ID] = ApplyStatus{AP: ap.ID, Service: service.ID, State: "acknowledged", At: time.Now()}
		}
	}
}
