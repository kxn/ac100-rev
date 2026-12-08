package admin

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uacgo/cweng"
)

type wlanPreparedCommand struct {
	Command     Service
	Radio, Slot uint8
	Version     string
	Operation   uint8
}
type wlanServicePlan struct {
	Commands []wlanPreparedCommand
	Error    error
}
type wlanBatchPlansKey struct{}

// Prepare every service before the first user-defined worker is accepted.
// The native callback scans radio/slot, independently of Web service order.
func (m *Manager) prepareWLANBatch(ctx context.Context, ap cweng.APStatus, cfg Config) context.Context {
	plans := map[string]wlanServicePlan{}
	for _, service := range cfg.Services {
		version := serviceVersion(service, ap, cfg)
		m.mu.Lock()
		previous := m.status[ap.ID+"/"+service.ID]
		done := m.applied[ap.ID+"/"+service.ID] == version && ((previous.State != "failed" && previous.State != "blocked") || time.Since(previous.At) < 30*time.Second) && !m.wlanServicePendingLocked(ap.ID, service.ID)
		if !done && m.applied[ap.ID+"/"+service.ID] != version {
			if state := m.wlanPackets[ap.ID]; state != nil {
				for _, p := range state.Slots {
					if p.Service == service.ID && p.Flight == nil && p.Kind&15 == 0 && p.Completed == version {
						p.Intent = false
					}
				}
			}
		}
		owned := len(m.assignments[ap.ID][service.ID]) != 0
		m.mu.Unlock()
		if done {
			continue
		}
		target := serviceTargets(service, ap.ID, cfg)
		if !target && !owned {
			continue
		}
		if !target {
			service.Enabled = false
		}
		if !service.Enabled && !owned && !(ap.HasCapability(63) && target && !service.Deleting) {
			continue
		}
		commands, err := m.prepareWLANCommands(ctx, ap, service, cfg)
		plans[service.ID] = wlanServicePlan{Commands: commands, Error: err}
	}
	var deliveries []*checksumDelivery
	m.inventoryMu.Lock()
	m.mu.Lock()
	if _, _, current := m.masterPolicyContextLocked(ctx, ap); current {
		for _, service := range cfg.Services {
			plan, exists := plans[service.ID]
			if !exists {
				continue
			}
			if plan.Error != nil && len(plan.Commands) == 0 {
				if state := m.wlanPackets[ap.ID]; state != nil {
					for _, p := range state.Slots {
						if p.Service == service.ID && p.Flight == nil {
							p.Failed = p.Version
							p.Kind &= 0xf0
							p.Completed = ""
						}
					}
				}
			}
			for _, command := range plan.Commands {
				m.queueWLANCommandLocked(ap, command.Command, command.Radio, command.Slot, command.Version, command.Operation)
			}
		}
		// A matching-checksum master has no WLAN packet to enqueue. The
		// other branch submits these helpers just after accepting its worker.
		if state := m.wlanPacketStateLocked(ap); !state.Waiting && state.Stream == nil {
			deliveries = m.queueWLANMasterMulticastLocked(ctx, ap)
		}
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	for _, delivery := range deliveries {
		m.observeChecksumDelivery(delivery)
	}
	return context.WithValue(ctx, wlanBatchPlansKey{}, plans)
}

func (m *Manager) applyWLANPlan(ctx context.Context, ap cweng.APStatus, plan wlanServicePlan) error {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return fmt.Errorf("AP master callback superseded")
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return fmt.Errorf("AP master callback superseded")
	}
	for _, command := range plan.Commands {
		m.queueWLANCommandLocked(ap, command.Command, command.Radio, command.Slot, command.Version, command.Operation)
	}
	flight, ticket, err := m.startWLANStreamLocked(ctx, ap)
	var deliveries []*checksumDelivery
	if err == nil {
		deliveries = m.queueWLANMasterMulticastLocked(ctx, ap)
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if ticket != nil {
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, flight, err) })
	}
	for _, delivery := range deliveries {
		m.observeChecksumDelivery(delivery)
	}
	if err == nil {
		wait, cancel := context.WithTimeout(ctx, 4*time.Second)
		err = waitWLANStream(wait, flight)
		cancel()
	}
	return errors.Join(plan.Error, err)
}

func (m *Manager) prepareWLANCommands(ctx context.Context, ap cweng.APStatus, s Service, cfg Config) (commands []wlanPreparedCommand, err error) {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return commands, fmt.Errorf("AP master callback superseded")
	}
	policy, ok := serviceByID(cfg, s.ID)
	if !ok {
		policy = s
	}
	version := serviceVersion(policy, ap, cfg)
	s.Enabled = s.Enabled && !s.Deleting
	ctx = m.itemContext(ctx, "service:"+s.ID)
	m.event("wlan.apply", "ap_id", ap.ID, "session", ap.ConnectedAt, "service_id", s.ID, "ssid", s.SSID, "enabled", s.Enabled, "security", s.Security, "radios", selectedServiceRadios(s, ap), "config_version", cfg.Version)
	staged := false
	defer func() {
		if err != nil {
			err = serviceApplyError{staged, err}
		}
	}()
	if ap.Radios <= 0 || ap.Radios > 31 {
		return commands, errors.New("AP has not reported any radios")
	}
	selected := selectedServiceRadios(s, ap)
	addConfigured := (s.Enabled || ap.HasCapability(63)) && !s.Deleting && serviceTargets(s, ap.ID, cfg)
	// Validate every selected target before staging any radio. Incompatible
	// security on a second radio must not leave the first partially configured.
	for _, capability := range ap.Capabilities {
		bound, _ := binding(s, ap.ID, capability.RadioID)
		if addConfigured && selected[capability.RadioID] && bound && !radioDisabled(cfg, ap.ID, capability.RadioID) {
			if err := validateServiceCapability(s, ap, capability.RadioID); err != nil {
				return commands, err
			}
			wanted := requestedWLAN(s, ap.ID, capability.RadioID)
			if old := m.assigned(ap.ID, s.ID, capability.RadioID); wanted != 0 && old != 0 && old != wanted {
				continue // The unbind pass releases copied-slot moves before allocation.
			}
			if _, err := m.allocateRequested(ap.ID, s.ID, capability.RadioID, capability.MaxSSID, wanted); err != nil {
				return commands, err
			}
		}
	}
	for radio := uint8(1); radio <= uint8(ap.Radios); radio++ {
		bound, vlan := binding(s, ap.ID, radio)
		add := addConfigured && selected[radio] && bound
		enabled := s.Enabled && add
		m.mu.Lock()
		slot := m.assignments[ap.ID][s.ID][radio]
		owned := slot != 0
		m.mu.Unlock()
		wanted := requestedWLAN(s, ap.ID, radio)
		if wanted != 0 && slot != 0 && slot != wanted {
			enabled, add = false, false
		}
		if add && radioDisabled(cfg, ap.ID, radio) {
			continue
		}
		if !add && !owned {
			continue
		}
		if add {
			max := 0
			for _, c := range ap.Capabilities {
				if c.RadioID == radio {
					max = c.MaxSSID
				}
			}
			var err error
			slot, err = m.allocateRequested(ap.ID, s.ID, radio, max, wanted)
			if err != nil {
				return commands, err
			}
		}
		if slot == 0 {
			continue
		}

		command := s
		command.WLAN = slot
		o := serviceOptions(s)
		o.VLAN = vlan
		command.Options = &o
		command.Enabled = enabled
		operation := wlanCommandOperation(ap, command, policy, cfg, radio)
		if add {
			if err := validateServiceCapability(command, ap, radio); err != nil {
				return commands, err
			}
		}
		m.mu.Lock()
		pending := m.wlanPacketStateLocked(ap).Slots[[2]uint8{radio, slot}]
		prepared := pending != nil && pending.Intent && pending.Service == s.ID && pending.Version == version && pending.Failed != version && pending.Operation == operation && (pending.Command == nil || pending.Command.Enabled == command.Enabled) && (!add || m.owned[ap.ID][slot][radio])
		m.mu.Unlock()
		if !prepared {
			if !m.dirtyWLANConfiguration(ap, generation) {
				return commands, fmt.Errorf("AP master callback superseded")
			}
			if add {
				if err := m.stageCurrentWLAN(ctx, ap, s.ID, radio, slot, true); err != nil {
					return commands, err
				}
			}
		}
		staged = true
		commands = append(commands, wlanPreparedCommand{Command: command, Radio: radio, Slot: slot, Version: version, Operation: operation})

	}
	return commands, nil
}
