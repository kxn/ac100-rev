package admin

import (
	"fmt"
	"path/filepath"
	"time"
	"uacgo/cweng"
)

// UpsertPreparedAP preserves stored-model precedence, then resolves APDB
// metadata before choosing single- versus paired-entry creation. It runs
// with the reporting transport locked, never while holding Manager.mu.
func (m *Manager) UpsertPreparedAP(ap *cweng.APEntry, prepare func() error, initialize func(*cweng.APEntry, bool) error) error {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	if err := m.checkConfigurationRestore(); err != nil {
		return err
	}
	id := ap.MAC
	if id == "" {
		id = ap.Serial
	}
	old, exists := m.identities[id]
	if exists && ap.ModelID == 0 {
		ap.ModelID = old.Model
	}
	if err := prepare(); err != nil {
		return err
	}
	if exists && ap.HDAPPairReported {
		if _, peerExists := m.identities[ap.HDAPPeerMAC]; !peerExists {
			return fmt.Errorf("HDAP peer entry does not exist")
		}
	}
	if exists && old.HDAP != nil {
		ap.HDAPPeerID, ap.HDAPBaseID = old.HDAP.HDAPPeerID, old.HDAP.HDAPBaseID
	}
	if !exists && ap.HDAPModel {
		return m.createHDAPLocked(ap, initialize)
	}
	return m.upsertAPLocked(ap, func(first bool) error { return initialize(ap, first) })
}

// inventoryMu held. apmngr_hdap_add allocates both IDs first, associates
// smaller MAC with the first ID, then invokes creation listeners in that
// order. The peer is an offline inventory entry, never another transport.
func (m *Manager) createHDAPLocked(ap *cweng.APEntry, initialize func(*cweng.APEntry, bool) error) error {
	if !ap.HDAPPairReported || ap.HDAPPeerMAC == "00:00:00:00:00:00" {
		return fmt.Errorf("HDAP creation requires a nonzero peer declaration")
	}
	if _, exists := m.identities[ap.HDAPPeerMAC]; exists {
		return fmt.Errorf("HDAP peer entry already exists")
	}
	if ap.ConnectionTime.IsZero() {
		ap.ConnectionTime = time.Now()
	}
	for _, id := range []string{ap.MAC, ap.HDAPPeerMAC} {
		if cutoff, removed := m.apRemovals[id]; removed && !ap.ConnectionTime.After(cutoff) {
			return fmt.Errorf("HDAP creation belongs to a deleted generation")
		}
	}
	used := map[uint32]bool{}
	for _, row := range m.identities {
		used[row.ID] = true
	}
	ids := [2]uint32{}
	for i := range ids {
		for used[ids[i]] && ids[i] < 0xffff {
			ids[i]++
		}
		if ids[i] == 0xffff {
			return fmt.Errorf("HDAP requires two available AP identity IDs")
		}
		used[ids[i]] = true
	}
	peer := *ap
	peer.MAC, peer.HDAPPeerMAC, peer.HDAPDirection = ap.HDAPPeerMAC, ap.MAC, 3-ap.HDAPDirection
	peer.LocalIP, peer.Serial = [4]byte{}, ""
	entries := []*cweng.APEntry{ap, &peer}
	if ap.HDAPDirection == 2 {
		entries[0], entries[1] = entries[1], entries[0]
	}
	for i, entry := range entries {
		other := ids[1-i]
		entry.EntryID, entry.HDAPBaseID, entry.HDAPPeerID = ids[i], ids[0], &other
	}
	next := cloneMap(m.identities)
	snapshots := make([]cweng.APStatus, 0, 2)
	m.mu.Lock()
	cfg := m.config
	cfg.APProfiles = append([]APProfile{}, cfg.APProfiles...)
	cfg.Radios = append([]RadioSetting{}, cfg.Radios...)
	inherited := map[string]bool{}
	changed := false
	for _, entry := range entries {
		var profile APProfile
		found := false
		for _, stored := range cfg.APProfiles {
			if stored.AP == entry.MAC {
				profile, found = stored, true
				break
			}
		}
		if !found && !hasString(cfg.RetiredAPs, entry.MAC) {
			var err error
			profile, _, err = m.initialAPProfileLocked(cfg, entry.OfflineStatus(), true)
			if err != nil {
				m.mu.Unlock()
				return err
			}
			cfg.APProfiles = append(cfg.APProfiles, profile)
			inherited[entry.MAC] = profile.InitialTemplate != ""
			changed = true
		}
		if profile.Name != "" {
			entry.Name = profile.Name
		}
		snapshot := entry.OfflineStatus()
		row := apIdentity{ID: entry.EntryID, Model: entry.ModelID, Connection: entry.ConnectionTime, HDAP: &snapshot}
		if entry.FirmwareID != "" {
			row.FirmwareID = entry.FirmwareID
			row.BlockedFirmware = append([]string(nil), entry.BlockedFirmware...)
		}
		row.VapParent = entry.VapParent
		next[entry.MAC] = row
		snapshots = append(snapshots, snapshot)
	}
	if err := planHDAPCreationRadios(&cfg, entries, inherited); err != nil {
		m.mu.Unlock()
		return err
	}
	for _, entry := range entries {
		if _, created := inherited[entry.MAC]; !created {
			continue
		}
		ap, err := radioFrequencyAP(cfg, entry.OfflineStatus())
		if err != nil {
			m.mu.Unlock()
			return err
		}
		for _, p := range cfg.APProfiles {
			if p.AP == entry.MAC {
				if err := m.initializeTemplateWLANsLocked(&cfg, ap, p.InitialTemplate); err != nil {
					m.mu.Unlock()
					return err
				}
				break
			}
		}
		if err := m.initializeChildWLANsLocked(&cfg, ap); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	if changed {
		if err := m.saveAPEventConfig(cfg); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.mu.Unlock()
	// One identity image commits both links. If writing known-aps is
	// interrupted, startup reconstructs missing offline peers from it.
	if err := atomicJSON(m.inventoryPath(), next); err != nil {
		return err
	}
	m.mu.Lock()
	m.identities = next
	for _, snapshot := range snapshots {
		m.known[snapshot.ID] = snapshot
	}
	err := atomicJSON(filepath.Join(filepath.Dir(m.path), "known-aps.json"), m.known)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.engine.RestoreMeshInventory(snapshots)
	// Both database entries are visible before the first callback, as in
	// native DB-add -> sync -> low-MAC/upper-MAC creation notifications.
	for _, entry := range entries {
		if err := initialize(entry, true); err != nil {
			return err
		}
	}
	return nil
}

// Identity snapshots are only a durable description of paired records.
// They never restore an online session or overwrite a newer observation.
func (m *Manager) restoreHDAPIdentities() {
	for id, row := range m.identities {
		if row.HDAP == nil {
			continue
		}
		known, exists := m.known[id]
		if !exists {
			known = *row.HDAP
		}
		known.HDAPPeerID, known.HDAPBaseID = row.HDAP.HDAPPeerID, row.HDAP.HDAPBaseID
		known.HDAPModel = row.HDAP.HDAPModel
		known.ID, known.EntryID, known.ModelID = id, row.ID, row.Model
		if known.ConnectedAt.Before(row.Connection) {
			known.ConnectedAt = row.Connection
		}
		known.State, known.Online = "OFFLINE", false
		m.known[id] = known
	}
}
