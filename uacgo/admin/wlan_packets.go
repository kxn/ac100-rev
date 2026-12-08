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
	Connection time.Time
	Waiting    bool
	Slots      map[[2]uint8]*wlanPacketSlot
}
type wlanPacketSlot struct {
	Operation                           uint8
	Intent                              bool
	Kind                                uint8
	Service, Version, Completed, Failed string
	Flight                              *wlanPacketFlight
}
type wlanPacketFlight struct {
	Remaining            int
	Error                error
	Done                 chan struct{}
	Version, Service     string
	Kind                 uint8
	Generation, Revision uint64
}

func (m *Manager) wlanPacketStateLocked(ap cweng.APStatus) *wlanPacketState {
	if m.wlanPackets == nil {
		m.wlanPackets = map[string]*wlanPacketState{}
	}
	s := m.wlanPackets[ap.ID]
	if s == nil || !s.Connection.Equal(ap.ConnectedAt) {
		s = &wlanPacketState{Connection: ap.ConnectedAt, Slots: map[[2]uint8]*wlanPacketSlot{}}
		m.wlanPackets[ap.ID] = s
	}
	return s
}

func (m *Manager) queueWLANIntentLocked(ap cweng.APStatus, sid, version string, radio, slot, operation uint8) *wlanPacketSlot {
	s := m.wlanPacketStateLocked(ap)
	key := [2]uint8{radio, slot}
	p := s.Slots[key]
	if p == nil {
		p = &wlanPacketSlot{}
		s.Slots[key] = p
	}
	if p.Service == sid && p.Version == version && p.Intent && p.Failed != version {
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
	p.Service, p.Version, p.Failed = sid, version, ""
	p.Intent = true
	p.Operation = operation
	p.Completed = ""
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

func (m *Manager) finishWLANPacket(ap cweng.APStatus, radio, slot uint8, flight *wlanPacketFlight, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil && flight.Error == nil {
		flight.Error = err
	}
	state := m.wlanPackets[ap.ID]
	if state == nil || !state.Connection.Equal(ap.ConnectedAt) {
		flight.Remaining--
		if flight.Remaining == 0 {
			close(flight.Done)
		}
		return
	}
	p := state.Slots[[2]uint8{radio, slot}]
	flight.Remaining--
	if flight.Remaining != 0 {
		return
	}
	if p != nil && p.Flight == flight {
		p.Flight = nil
		if flight.Error != nil {
			p.Failed = flight.Version
		} else if p.Intent && p.Kind&15 == 0 && p.Version == flight.Version {
			p.Completed = flight.Version
		}
		if flight.Error == nil && (flight.Kind == 2 || flight.Kind == 0) && m.masterPolicyCurrentLocked(ap, flight.Generation) && m.batchRevision[ap.ID] == flight.Revision && !m.slotAssignedLocked(ap.ID, radio, slot) {
			m.noteWLANDeleteLocked(ap.ID, radio, slot)
		}
		if flight.Error == nil && m.masterPolicyCurrentLocked(ap, flight.Generation) {
			cfg := effectiveRadioConfig(m.config, ap)
			if service, ok := serviceByID(cfg, flight.Service); ok {
				service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
				version := serviceVersion(service, ap, cfg)
				if m.wlanServiceReadyLocked(ap, service.ID, version) {
					m.applied[ap.ID+"/"+service.ID] = version
					m.status[ap.ID+"/"+service.ID] = ApplyStatus{AP: ap.ID, Service: service.ID, State: "acknowledged", At: time.Now()}
				}
			}
		}
	}
	close(flight.Done)
	m.wakeConfiguration()
}

// Queue the core and its dependent attributes together. Completion follows
// all packets, not the caller's four-second observation deadline.
func (m *Manager) requestWLANPacket(ctx context.Context, ap cweng.APStatus, command Service, cfg Config, radio, slot uint8) error {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return fmt.Errorf("AP master callback superseded")
	}
	policy, ok := serviceByID(cfg, command.ID)
	if !ok {
		policy = command
	}
	operation := uint8(2)
	bound, _ := binding(policy, ap.ID, radio)
	if command.Enabled || ap.HasCapability(63) && !policy.Deleting && bound && selectedServiceRadios(policy, ap)[radio] && serviceTargets(policy, ap.ID, cfg) {
		operation = 1
	}
	return m.requestWLANIntent(ctx, ap, generation, command, radio, slot, serviceVersion(policy, ap, cfg), operation)
}

func (m *Manager) requestWLANIntent(ctx context.Context, ap cweng.APStatus, generation uint64, command Service, radio, slot uint8, version string, operation uint8) error {
	intentQueued := false
	for {
		m.mu.Lock()
		if !m.masterPolicyCurrentLocked(ap, generation) {
			m.mu.Unlock()
			return fmt.Errorf("AP master callback superseded")
		}
		state := m.wlanPacketStateLocked(ap)
		p := state.Slots[[2]uint8{radio, slot}]
		if !intentQueued {
			// A newer DB edit collected while this reconciler waited is
			// already queued; the older snapshot must not replace it.
			keep := false
			if p != nil && p.Intent && (p.Service != command.ID || p.Version != version) {
				latest := effectiveRadioConfig(m.config, ap)
				if service, ok := serviceByID(latest, p.Service); ok {
					service.Enabled = service.Enabled && serviceOptions(service).Schedule.active(time.Now())
					keep = serviceVersion(service, ap, latest) == p.Version
				} else {
					keep = p.Kind&15 != 1 && p.Service == command.ID
				}
			}
			if !keep {
				p = m.queueWLANIntentLocked(ap, command.ID, version, radio, slot, operation)
			}
			intentQueued = true
		}
		if p == nil {
			m.mu.Unlock()
			return fmt.Errorf("AP WLAN intent superseded")
		}
		if old := p.Flight; old != nil {
			m.mu.Unlock()
			select {
			case <-old.Done:
				if old.Error != nil {
					return old.Error
				}
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		if p.Kind&15 == 0 {
			m.mu.Unlock()
			return nil
		}
		flight := &wlanPacketFlight{Done: make(chan struct{}), Service: p.Service, Version: p.Version, Remaining: 1, Generation: generation, Revision: m.batchRevision[ap.ID]}
		// Construction happens at the FIFO head, after preceding ACK/retry work.
		// Later DB events may replace/cancel the intent before this callback runs.
		ticket, err := m.engine.QueueBuildAP(ctx, ap, func() ([]cweng.CommandRequest, bool, error) {
			m.inventoryMu.Lock()
			defer m.inventoryMu.Unlock()
			m.mu.Lock()
			current, known := m.known[ap.ID]
			if known && (!current.ConnectedAt.Equal(ap.ConnectedAt) || !current.ConfigurationActive()) {
				m.mu.Unlock()
				return nil, false, fmt.Errorf("AP master callback superseded")
			}
			state := m.wlanPackets[ap.ID]
			if state == nil || !state.Connection.Equal(ap.ConnectedAt) || state.Slots[[2]uint8{radio, slot}] != p || p.Flight != flight || !p.Intent {
				m.mu.Unlock()
				return nil, false, fmt.Errorf("AP WLAN producer superseded")
			}
			kind := p.Kind & 15
			owner := ""
			for sid, radios := range m.assignments[ap.ID] {
				if radios[radio] == slot {
					owner = sid
					break
				}
			}
			// Allocation can reuse a logically freed slot while this deferred
			// callback waits behind another command. It must never delete or
			// install the former owner over the replacement.
			if owner != p.Service && (owner != "" || kind == 1) {
				kind = 0
				p.Kind &= 0xf0
			}
			wire := command
			if p.Service != command.ID || p.Version != version {
				latest := effectiveRadioConfig(m.config, ap)
				service, exists := serviceByID(latest, p.Service)
				if exists {
					wire = service
					wire.Enabled = wire.Enabled && serviceOptions(wire).Schedule.active(time.Now())
					_, vlan := binding(wire, ap.ID, radio)
					options := serviceOptions(wire)
					options.VLAN = vlan
					wire.Options = &options
				} else if kind == 1 {
					kind = 0
					p.Kind = 0
				}
			}
			wire.WLAN = slot
			if kind != 1 {
				wire.Enabled = false
			}
			flight.Service, flight.Version = p.Service, p.Version
			if kind != 0 {
				flight.Kind = kind
			}
			flight.Revision = m.batchRevision[ap.ID]
			flight.Generation = m.masterPolicyGenerations[ap.ID]
			if kind == 0 {
				m.mu.Unlock()
				return nil, false, nil
			}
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
			if kind != 1 {
				if err := m.activateWLANDeleteChecksumLocked(ap, flight.Generation); err != nil {
					m.mu.Unlock()
					return nil, false, err
				}
			}
			m.mu.Unlock()
			if !wire.Enabled {
				m.observeLocationDisabled(ap, radio, slot, time.Now())
			}
			return packets, true, nil
		})
		if err != nil {
			p.Failed = version
			p.Kind &= 0xf0
			p.Intent = false
			m.drainWLANPacketStateLocked(ap)
			m.mu.Unlock()
			return err
		}
		p.Flight = flight
		m.mu.Unlock()
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, radio, slot, flight, err) })
		select {
		case <-flight.Done:
			if flight.Error != nil {
				return flight.Error
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		if flight.Kind != 3 {
			return nil
		}
	}
}

func (m *Manager) drainWLANPacketStateLocked(ap cweng.APStatus) {
	state := m.wlanPackets[ap.ID]
	if state == nil || !state.Connection.Equal(ap.ConnectedAt) {
		return
	}
	for _, p := range state.Slots {
		if p.Flight != nil || p.Kind&15 != 0 {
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
		if !service.Enabled || service.Deleting || !serviceTargets(service, ap.ID, cfg) {
			continue
		}
		version := serviceVersion(service, ap, cfg)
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
					m.event("wlan.matching_master_binding_failed", "ap_id", ap.ID, "service_id", service.ID, "error", err.Error())
					continue
				}
			}
			if !m.owned[ap.ID][slot][radio] {
				if err := m.stageWLANLocked(ap.ID, service.ID, radio, slot, true); err != nil {
					m.event("wlan.matching_master_ownership_failed", "ap_id", ap.ID, "service_id", service.ID, "error", err.Error())
					continue
				}
			}
			state.Slots[[2]uint8{radio, slot}] = &wlanPacketSlot{Operation: 1, Intent: true, Kind: 0x10, Service: service.ID, Version: version, Completed: version}
			found = true
		}
		if found && m.wlanServiceReadyLocked(ap, service.ID, version) {
			m.applied[ap.ID+"/"+service.ID] = version
			m.status[ap.ID+"/"+service.ID] = ApplyStatus{AP: ap.ID, Service: service.ID, State: "acknowledged", At: time.Now()}
		}
	}
}
