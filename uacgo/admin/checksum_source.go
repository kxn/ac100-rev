package admin

import (
	"encoding/json"
	"fmt"
	"uacgo/cweng"
)

// A native DB checksum write and its later packet-worker drain are separate
// operations. JCS deletion calculates after disable, before deleting bindings.
// Keep that source until a later native producer replaces the checksum write.
type nativeChecksumDatabaseSnapshot struct {
	AP       cweng.APStatus
	Before   Config
	After    Config
	Bindings WLANAssignments
	Pending  bool
	Ready    bool
	Sum      [16]byte
	Final    [16]byte
}

// mu held, after durable unbind succeeds but before publishing its new rows.
// Inventory is not read here: Join owns inventoryMu and may itself save config.
func (m *Manager) captureWLANDeleteChecksumLocked(ap cweng.APStatus, cfg Config) {
	last := -1
	for i, s := range cfg.Services {
		if s.Deleting && len(m.assignments[ap.ID][s.ID]) != 0 {
			last = i
		}
	}
	if last < 0 || !ap.SupportsConfigurationChecksum() {
		return
	}
	b, _ := json.Marshal(cfg)
	var after Config
	_ = json.Unmarshal(b, &after)
	after.RegionRadios = cloneRegionRadios(cfg.RegionRadios)
	after.meshInventory = cloneMap(cfg.meshInventory)
	before := after
	before.Services = append([]Service(nil), after.Services...)
	before.Services[last].Deleting, before.Services[last].Enabled = false, false
	if m.checksumSources == nil {
		m.checksumSources = map[string]*nativeChecksumDatabaseSnapshot{}
	}
	b, _ = json.Marshal(m.assignments[ap.ID])
	var bindings map[string]map[uint8]uint8
	_ = json.Unmarshal(b, &bindings)
	m.checksumSources[ap.ID] = &nativeChecksumDatabaseSnapshot{
		AP: ap, Before: before, After: after,
		Bindings: WLANAssignments{ap.ID: bindings}, Pending: true,
	}
}

// inventoryMu and mu held. The source views are immutable and do not borrow
// current logical assignments, which have already discarded the deleted row.
func (m *Manager) nativeChecksumValueLocked(ap cweng.APStatus, raw Config) ([16]byte, error) {
	db, err := m.nativeConfigurationDatabaseLocked(ap, raw)
	if err != nil {
		return [16]byte{}, err
	}
	current := db.Checksum()
	s := m.checksumSources[ap.ID]
	if s == nil || s.Pending {
		return current, nil
	}
	if s.AP.EntryID != ap.EntryID || roamingRole(s.AP) != roamingRole(ap) ||
		s.AP.HasCapability(43) != ap.HasCapability(43) || s.AP.HasCapability(63) != ap.HasCapability(63) ||
		s.AP.HasCapability(65) != ap.HasCapability(65) {
		delete(m.checksumSources, ap.ID)
		return current, nil
	}
	view := &Manager{identities: m.identities, assignments: s.Bindings}
	if !s.Ready {
		after, err := view.nativeConfigurationDatabaseLocked(s.AP, s.After)
		if err != nil {
			return [16]byte{}, fmt.Errorf("deleted WLAN checksum baseline: %w", err)
		}
		s.Final = after.Checksum()
		if current != s.Final {
			delete(m.checksumSources, ap.ID)
			return current, nil
		}
		before, err := view.nativeConfigurationDatabaseLocked(s.AP, s.Before)
		if err != nil {
			return [16]byte{}, fmt.Errorf("pre-delete WLAN checksum source: %w", err)
		}
		s.Sum, s.Ready = before.Checksum(), true
		// The two values now suffice; do not retain copies of the full config
		// for every AP throughout a long-lived process.
		s.Before, s.After, s.Bindings = Config{}, Config{}, nil
	}
	if current != s.Final {
		delete(m.checksumSources, ap.ID)
		return current, nil
	}
	return s.Sum, nil
}

// A subsequent DB producer updates from the now-current database. Pending
// deletion production is activated separately when its DELETE is submitted.
func (m *Manager) replaceActiveChecksumSourceLocked(ap string) {
	if s := m.checksumSources[ap]; s != nil && !s.Pending {
		delete(m.checksumSources, ap)
	}
}

// After accepted DELETE submission, before waiting for its ACK. Do not arm
// here: the native WLAN worker arms only after its pending packet list drains.
func (m *Manager) activateWLANDeleteChecksum(ap cweng.APStatus, generation uint64) error {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activateWLANDeleteChecksumLocked(ap, generation)
}

// inventoryMu and mu held by the packet construction callback.
func (m *Manager) activateWLANDeleteChecksumLocked(ap cweng.APStatus, generation uint64) error {
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return fmt.Errorf("AP master callback superseded")
	}
	s := m.checksumSources[ap.ID]
	if s == nil || !s.Pending {
		return nil
	}
	s.Pending = false
	m.requestWLANChecksumTimerLocked(ap)
	sum, err := m.nativeChecksumValueLocked(ap, m.config)
	if err != nil {
		// Retain the existing explicit JSON transition for incomplete sources;
		// do not label a final-state native digest as the pre-delete value.
		m.event("configuration.checksum_snapshot_unresolved", "ap_id", ap.ID, "error", err.Error())
		return nil
	}
	return m.engine.SetDesiredConfigChecksum(ap.ID, sum)
}
