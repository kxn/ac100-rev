package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
	"uacgo/cweng"
)

// Logical bindings and possible AP cache contents share one durable record.
// An unbound Owned slot is a deletion intent, independent of any service row.
// It survives restart until a committed DELETE or a replacement ADD.
type wlanState struct {
	Assignments WLANAssignments                     `json:"assignments"`
	Owned       map[string]map[uint8]map[uint8]bool `json:"owned"`
}

type commitSettlement struct {
	State      string
	Version    string
	Connection time.Time
	Generation uint64
	Revision   uint64
}

func (m *Manager) dirtyAP(ap string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirtyAPLocked(ap)
}

func (m *Manager) dirtyAPLocked(ap string) {
	m.batchRevision[ap]++
	delete(m.applied, ap+"/configuration-commit")
	delete(m.settling, ap)
	delete(m.settled, ap)
}

func (m *Manager) loadWLANState() error {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "wlan-state.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var state wlanState
	if err = json.Unmarshal(b, &state); err != nil {
		return fmt.Errorf("WLAN state: %w", err)
	}
	if state.Assignments == nil || state.Owned == nil {
		return fmt.Errorf("incomplete WLAN state")
	}
	m.assignments, m.owned = state.Assignments, state.Owned
	compactWLANState(&state)
	return nil
}

func compactWLANState(state *wlanState) {
	for ap, services := range state.Assignments {
		for id, radios := range services {
			if len(radios) == 0 {
				delete(services, id)
			}
		}
		if len(services) == 0 {
			delete(state.Assignments, ap)
		}
	}
	for ap, slots := range state.Owned {
		for slot, radios := range slots {
			for radio, owned := range radios {
				if !owned {
					delete(radios, radio)
				}
			}
			if len(radios) == 0 {
				delete(slots, slot)
			}
		}
		if len(slots) == 0 {
			delete(state.Owned, ap)
		}
	}
}
func (m *Manager) saveWLANState() error {
	return atomicJSON(filepath.Join(filepath.Dir(m.path), "wlan-state.json"), wlanState{m.assignments, m.owned})
}

func (m *Manager) validateWLANState() error {
	if m.assignments == nil || m.owned == nil {
		return fmt.Errorf("incomplete persisted WLAN state")
	}
	for ap, services := range m.assignments {
		used := map[[2]uint8]string{}
		for sid, radios := range services {
			for radio, slot := range radios {
				if ap == "" || sid == "" || radio == 0 || radio > 31 || slot == 0 || slot > 16 {
					return fmt.Errorf("invalid persisted WLAN reservation")
				}
				k := [2]uint8{radio, slot}
				if other, exists := used[k]; exists && other != sid {
					return fmt.Errorf("duplicate persisted WLAN slot on AP %s radio %d", ap, radio)
				}
				used[k] = sid
			}
		}
	}
	for ap, slots := range m.owned {
		for slot, radios := range slots {
			for radio, owned := range radios {
				if owned && (ap == "" || radio == 0 || radio > 31 || slot == 0 || slot > 16) {
					return fmt.Errorf("invalid persisted WLAN cache ownership")
				}
			}
		}
	}
	return nil
}
func (m *Manager) stageWLAN(ap, sid string, radio, slot uint8, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stageWLANLocked(ap, sid, radio, slot, enabled)
}

func (m *Manager) stageCurrentWLAN(ctx context.Context, ap cweng.APStatus, sid string, radio, slot uint8, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	generation, ok := ctx.Value(masterPolicyGenerationKey{}).(uint64)
	if !ok || !m.masterPolicyCurrentLocked(ap, generation) {
		return fmt.Errorf("AP master callback superseded")
	}
	return m.stageWLANLocked(ap.ID, sid, radio, slot, enabled)
}

// m.mu held. A logical unbind precedes the native event callback/transport.
// Keep Owned as a durable tombstone: the AP can still have the old cache/VAP.
func (m *Manager) prepareWLANUnbindsLocked(ap cweng.APStatus, cfg Config) error {
	return m.prepareWLANUnbindsFilteredLocked(ap, cfg, false)
}

func (m *Manager) prepareDeletedWLANUnbindsLocked(ap cweng.APStatus, cfg Config) error {
	return m.prepareWLANUnbindsFilteredLocked(ap, cfg, true)
}

func (m *Manager) prepareWLANUnbindsFilteredLocked(ap cweng.APStatus, cfg Config, deletedOnly bool) error {
	var removals []struct {
		service     string
		radio, slot uint8
	}
	for sid, radios := range m.assignments[ap.ID] {
		service, exists := serviceByID(cfg, sid)
		if deletedOnly && exists && !service.Deleting {
			continue
		}
		selected := selectedServiceRadios(service, ap)
		for radio, slot := range radios {
			if len(ap.Capabilities) == 0 && service.AutoBindFrequencies != nil {
				if _, explicit := apServiceBinding(service, ap.ID); !explicit {
					selected[radio] = true
				}
			} // A missing model cannot prove that a frequency binding disappeared.
			bound, _ := binding(service, ap.ID, radio)
			wanted := requestedWLAN(service, ap.ID, radio)
			if exists && !service.Deleting && serviceTargets(service, ap.ID, cfg) && selected[radio] && bound && (wanted == 0 || wanted == slot) {
				continue // Enable/schedule/RF state does not remove the DB binding.
			}
			removals = append(removals, struct {
				service     string
				radio, slot uint8
			}{sid, radio, slot})
		}
	}
	if len(removals) == 0 {
		return nil
	}
	next := m.copyWLANStateLocked()
	for _, r := range removals {
		delete(next.Assignments[ap.ID][r.service], r.radio)
	}
	compactWLANState(&next)
	if err := atomicJSON(filepath.Join(filepath.Dir(m.path), "wlan-state.json"), next); err != nil {
		return err
	}
	m.captureWLANDeleteChecksumLocked(ap, cfg)
	m.assignments, m.owned = next.Assignments, next.Owned
	for _, r := range removals {
		m.resetVAPFactsLocked(ap.ID, r.radio, r.slot)
	}
	return nil
}

// Configuration publication and startup also run this pass for offline APs.
// The durable Owned slot can be cleaned after the service itself is deleted.
func (m *Manager) prepareKnownWLANUnbindsLocked(cfg Config) error {
	for id := range m.assignments {
		ap, known := m.known[id]
		if !known {
			ap.ID = id
		}
		if err := m.prepareWLANUnbindsLocked(ap, cfg); err != nil {
			return err
		}
	}
	return nil
}

// Configuration publication releases only rows whose service is gone or
// deleting. Live binding/radio edits retain their physical slots until the
// reconciliation or DELETE/ADD batch reaches them.
func (m *Manager) prepareKnownDeletedWLANUnbindsLocked(cfg Config) error {
	for id := range m.assignments {
		ap, known := m.known[id]
		if !known {
			ap.ID = id
		}
		if err := m.prepareDeletedWLANUnbindsLocked(ap, cfg); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) copyWLANStateLocked() wlanState {
	b, _ := json.Marshal(wlanState{m.assignments, m.owned})
	var next wlanState
	_ = json.Unmarshal(b, &next)
	return next
}

func (m *Manager) slotAssignedLocked(ap string, radio, slot uint8) bool {
	for _, radios := range m.assignments[ap] {
		if radios[radio] == slot {
			return true
		}
	}
	return false
}

type wlanDeleteEpoch struct {
	Connection time.Time
	Generation uint64
}

func (m *Manager) noteWLANDeleteLocked(ap string, radio, slot uint8) {
	if m.pendingDeletes[ap] == nil {
		m.pendingDeletes[ap] = map[uint8]map[uint8]bool{}
	}
	if m.pendingDeletes[ap][slot] == nil {
		m.pendingDeletes[ap][slot] = map[uint8]bool{}
	}
	m.pendingDeletes[ap][slot][radio] = true
}

func (m *Manager) stageWLANLocked(ap, sid string, radio, slot uint8, enabled bool) error {
	if enabled {
		next := m.copyWLANStateLocked()
		if next.Owned[ap] == nil {
			next.Owned[ap] = map[uint8]map[uint8]bool{}
		}
		if next.Owned[ap][slot] == nil {
			next.Owned[ap][slot] = map[uint8]bool{}
		}
		next.Owned[ap][slot][radio] = true
		// Write ahead of submission: a failed/late ACK cannot lose deletion intent.
		if err := atomicJSON(filepath.Join(filepath.Dir(m.path), "wlan-state.json"), next); err != nil {
			return err
		}
		m.assignments, m.owned = next.Assignments, next.Owned
		delete(m.pendingDeletes[ap][slot], radio)
		return nil
	}
	// Explicit logical removal helper. Production resolves all DB unbinds in
	// prepareWLANUnbindsLocked, then drains anonymous Owned tombstones.
	next := m.copyWLANStateLocked()
	if next.Assignments[ap][sid][radio] == slot {
		delete(next.Assignments[ap][sid], radio)
	}
	compactWLANState(&next)
	if err := atomicJSON(filepath.Join(filepath.Dir(m.path), "wlan-state.json"), next); err != nil {
		return err
	}
	m.assignments, m.owned = next.Assignments, next.Owned
	m.resetVAPFactsLocked(ap, radio, slot)
	m.noteWLANDeleteLocked(ap, radio, slot)
	return nil
}

// Delete every stale slot before any ADD can reuse it. The durable Owned
// tombstone needs no surviving service ID, so removed services and repeated
// copied-slot moves recover after a controller restart too.
func (m *Manager) deleteUnboundWLANs(ctx context.Context, ap cweng.APStatus) error {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return fmt.Errorf("AP master callback superseded")
	}
	m.mu.Lock()
	epoch := wlanDeleteEpoch{ap.ConnectedAt, generation}
	if m.wlanDeleteEpochs == nil {
		m.wlanDeleteEpochs = map[string]wlanDeleteEpoch{}
	}
	previous := m.wlanDeleteEpochs[ap.ID]
	if previous.Generation != epoch.Generation || !previous.Connection.Equal(epoch.Connection) {
		delete(m.pendingDeletes, ap.ID)
		m.wlanDeleteEpochs[ap.ID] = epoch
	}
	var slots [][2]uint8
	for slot, radios := range m.owned[ap.ID] {
		for radio, owned := range radios {
			if owned && !m.slotAssignedLocked(ap.ID, radio, slot) && !m.pendingDeletes[ap.ID][slot][radio] {
				slots = append(slots, [2]uint8{radio, slot})
			}
		}
	}
	m.mu.Unlock()
	sort.Slice(slots, func(i, j int) bool {
		return slots[i][0] < slots[j][0] || slots[i][0] == slots[j][0] && slots[i][1] < slots[j][1]
	})
	// Publish every anonymous deletion before launching the one AP worker.
	// Waiting for the first DELETE before producing the next slot changes
	// native cursor rewinds and loses coalescing with intervening DB events.
	type deletion struct {
		Radio, Slot      uint8
		Service, Version string
	}
	var commands []deletion
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return fmt.Errorf("AP master callback superseded")
	}
	for _, key := range slots {
		radio, slot := key[0], key[1]
		if m.slotAssignedLocked(ap.ID, radio, slot) || !m.owned[ap.ID][slot][radio] || m.pendingDeletes[ap.ID][slot][radio] {
			continue
		}
		m.dirtyAPLocked(ap.ID)
		m.requestWLANChecksumTimerLocked(ap)
		sid := fmt.Sprintf("wlan-delete:%d:%d", radio, slot)
		version := configurationKey(sid, ap.ConnectedAt)
		if state := m.wlanPackets[ap.ID]; state != nil && state.Connection.Equal(ap.ConnectedAt) {
			if pending := state.Slots[[2]uint8{radio, slot}]; pending != nil && pending.Intent && pending.Operation == 2 && (pending.Kind&15 == 0 || pending.Kind&15 == 2) {
				sid, version = pending.Service, pending.Version
			}
		}
		m.queueWLANCommandLocked(ap, Service{ID: sid, WLAN: slot}, radio, slot, version, 2)
		commands = append(commands, deletion{radio, slot, sid, version})
	}
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	if len(commands) == 0 {
		return nil
	}
	wait, cancel := context.WithTimeout(m.itemContext(ctx, "wlan-delete"), 4*time.Second)
	first := commands[0]
	err := m.requestWLANIntent(wait, ap, generation, Service{ID: first.Service, WLAN: first.Slot}, first.Radio, first.Slot, first.Version, 2)
	if err == nil {
		err = m.activateWLANDeleteChecksum(ap, generation)
	}
	cancel()
	if err != nil {
		return fmt.Errorf("WLAN deletions: %w", err)
	}
	m.mu.Lock()
	current = m.masterPolicyCurrentLocked(ap, generation) && m.batchRevision[ap.ID] == revision
	if current {
		for _, command := range commands {
			if !m.slotAssignedLocked(ap.ID, command.Radio, command.Slot) {
				m.noteWLANDeleteLocked(ap.ID, command.Radio, command.Slot)
			}
		}
	}
	m.mu.Unlock()
	if !current {
		return fmt.Errorf("AP WLAN deletion superseded")
	}

	return nil
}

// This completes controller bookkeeping after the batch ACK. Native AC slot
// removal does not wait for an AP cache/driver timer. The AP applies its cache
// asynchronously; epoch/revision checks prevent an old ACK releasing new work.
func (m *Manager) settleWLANs(ap, version string, connection time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settleWLANsLocked(ap, version, connection)
}

func (m *Manager) settleWLANsLocked(ap, version string, connection time.Time) error {
	st, ok := m.settling[ap]
	if !ok || st.Version != version || !st.Connection.Equal(connection) || st.Generation != m.masterPolicyGenerations[ap] || st.Revision != m.batchRevision[ap] {
		return nil
	}
	if current, known := m.known[ap]; known && (!current.ConnectedAt.Equal(connection) || !current.ConfigurationActive()) {
		return nil
	}
	// ACK settlement retires only transport tombstones. Logical DB slots
	// have already been released; a new owner of the same slot is never removed.
	next := m.copyWLANStateLocked()
	for slot, radios := range m.pendingDeletes[ap] {
		for radio, acknowledged := range radios {
			if acknowledged && !m.slotAssignedLocked(ap, radio, slot) {
				delete(next.Owned[ap][slot], radio)
			}
		}
	}
	compactWLANState(&next)
	if err := atomicJSON(filepath.Join(filepath.Dir(m.path), "wlan-state.json"), next); err != nil {
		return err
	}
	m.assignments, m.owned = next.Assignments, next.Owned
	delete(m.pendingDeletes, ap)
	delete(m.settling, ap)
	return nil
}
