package admin

import (
	"strings"
	"time"
	"uacgo/cweng"
)

// An AP may report statistics immediately after RUN, before the UI's inventory
// polling tick. Lifecycle facts initialize its session epoch synchronously.
func (m *Manager) observeAPState(ap cweng.APStatus) {
	m.mu.Lock()
	if m.removedAPStateLocked(ap) {
		m.mu.Unlock()
		return
	}
	ap = m.observedRadioFrequencyLocked(m.engine.RegionRFModelView(ap))
	old, exists := m.known[ap.ID]
	meshRoleChanged := exists && (roamingRole(old) != roamingRole(ap) || old.MeshParent != ap.MeshParent)
	if !exists || old.ConfigurationActive() != ap.ConfigurationActive() || old.State != ap.State || !old.ConnectedAt.Equal(ap.ConnectedAt) {
		m.event("ap.lifecycle", "ap_id", ap.ID, "session", ap.ConnectedAt, "online", ap.Online, "state", ap.State, "previous_state", old.State, "model", ap.Model, "hardware", ap.HardwareVersion, "ip", ap.LocalIP, "remote", ap.Address, "entry_id", ap.EntryID, "capabilities", ap.GeneralCapabilities, "sub_capabilities", ap.SubCapabilities, "radios", ap.Capabilities)
	}
	// Inventory creation time is not a session epoch. A connection can
	// start before an import and finish registration after it.
	if exists && old.ConnectedAt.After(ap.ConnectedAt) && (!old.InventoryOnly || ap.InventoryOnly) {
		m.mu.Unlock()
		return
	}
	if exists {
		m.expireMeshDiscoveryCAPLocked(old, ap)
	}
	if exists && old.ConnectedAt != ap.ConnectedAt {
		m.clearAPSessionLocked(ap.ID, old.ConnectedAt)
	}
	if exists && (old.ConnectedAt != ap.ConnectedAt || old.ConfigurationActive() && !ap.ConfigurationActive() || meshRoleChanged) {
		m.invalidateMasterPolicyLocked(ap.ID)
	}
	revision := m.nextAPStateRevisionLocked(ap.ID)
	m.noteMeshRFLossLocked(old, ap)
	m.updateLEDLifecycleLocked(old, ap)
	m.known[ap.ID] = ap
	m.syncRegionMeshOrderLocked()
	if !exists || old.EntryID != ap.EntryID {
		m.syncAPTraversalLocked(m.config, false)
	}
	m.noteWLANCAPChangeLocked(old, ap)
	// These are logical DB updates, also valid for offline/standby entries.
	// Transport producers retain their independent master/RUN gates.
	nextWLAN := m.config
	rfChanged := m.prepareMeshRFFactsLocked(&nextWLAN, cweng.APStatus{})
	if m.prepareWLANFactsLocked(&nextWLAN, ap) || rfChanged {
		if err := m.saveAPEventConfig(nextWLAN); err != nil {
			m.event("wlan.refresh_retry_failed", "ap_id", ap.ID, "error", eventError(err))
		} else {
			m.wlanCAPEvents = nil
			m.meshRFFreeze = nil
			m.config.meshRFHold = nil
		}
	}
	if meshRoleChanged && ap.ConfigurationActive() {
		m.wakeConfiguration()
		m.wakeWorkingChannels()
	}
	if ap.ConfigurationActive() && (!exists || !old.ConfigurationActive()) && (ap.HasCapability(4) || ap.HasCapability(51)) {
		m.wakeConfiguration()
	}
	if !exists || old.ConfigurationActive() != ap.ConfigurationActive() || !old.ConnectedAt.Equal(ap.ConnectedAt) {
		m.wakeWorkingChannels()
	}
	if ap.ConfigurationActive() && (!exists || !old.ConfigurationActive() || old.ConnectedAt != ap.ConnectedAt) {
		m.automaticAPJoinedLocked(ap)
	}
	if ap.ConfigurationActive() {
		m.seedHighPerformanceLocked(ap)
		if !exists || !old.Online || old.ConnectedAt != ap.ConnectedAt {
			m.commitHighPerformanceChannelsLocked(m.highPerformance.Channels, 0)
		}
	}
	if ap.ConfigurationActive() && (!exists || !old.ConfigurationActive() || old.ConnectedAt != ap.ConnectedAt) {
		next := m.config
		next, edcaChanged := m.compileEDCARules(next)
		if edcaChanged {
			if err := m.saveAPEventConfig(next); err != nil {
				m.status[ap.ID+"/group-strategy"] = ApplyStatus{AP: ap.ID, Service: "group-strategy", State: "failed", Error: err.Error(), At: time.Now()}
			}
		}
	}
	if !ap.ConfigurationActive() {
		m.balance.ForgetAP(ap.ID)
	}
	m.mu.Unlock()
	m.notifyClientAPState(ap, revision)
}

// Master entry invokes the registered configuration producers when the AP
// checksum differs. Keep slot ownership and staged deletion reservations.
func (m *Manager) resyncConfiguration(ap cweng.APStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.known[ap.ID]
	if !ok || current.ConnectedAt != ap.ConnectedAt {
		return
	}
	// OnMaster wakes another goroutine before this callback runs. Invalidate
	// that intervening batch as well as any batch from the previous master.
	m.invalidateMasterPolicyLocked(ap.ID)
	master := m.meshMasterSnapshots[ap.ID]
	keepRuntime := m.runtimeMasterResync[ap.ID].Equal(ap.ConnectedAt) && !ap.ConnectedAt.IsZero()
	delete(m.runtimeMasterResync, ap.ID)
	keepMesh := master.Connection.Equal(ap.ConnectedAt) && master.AwaitingResync
	if keepMesh {
		master.AwaitingResync = false
		m.meshMasterSnapshots[ap.ID] = master
	} else {
		delete(m.meshMasterSnapshots, ap.ID)
	}
	for key := range m.applied {
		if keepRuntime {
			if flight := m.runtimeControls[key]; flight != nil && flight.AP.ID == ap.ID && flight.AP.ConnectedAt.Equal(ap.ConnectedAt) && m.applied[key] == flight.Version {
				continue // Same master callback already submitted this request before the resync tail.
			}
			if key == ap.ID+"/master-working-channels" {
				continue
			}
			if key == ap.ID+"/working-channels" || key == ap.ID+"/working-channels-by-ssid" {
				continue
			}
		}
		if strings.HasPrefix(key, ap.ID+"/") && !(keepMesh && key == ap.ID+"/mesh-network") {
			delete(m.applied, key)
			delete(m.runtimeControls, key)
		}
	}
	if state := m.wlanPackets[ap.ID]; state != nil && state.Connection.Equal(ap.ConnectedAt) {
		// Keep the constructed nibble and session-owned operation, but no
		// old acknowledgement may satisfy this new master initialization.
		for _, pending := range state.Slots {
			pending.Intent = false
			pending.Completed = ""
		}
	}
	delete(m.settled, ap.ID)
	delete(m.settling, ap.ID)
	m.wakeWorkingChannels()
	m.wakeConfiguration()
}

func (m *Manager) wakeConfiguration() {
	select {
	case m.configurationWake <- struct{}{}:
	default:
	}
}

// Firmware endpoint validation at _apmngr_pkt_enter_reset_cb@554ae0 prevents
// old transports from changing a replacement AP. Go additionally has poll
// snapshots crossing callbacks, so retain a per-AP lifecycle revision.
type apStateNotification struct {
	AP       cweng.APStatus
	Revision uint64
}

func (m *Manager) nextAPStateRevisionLocked(id string) uint64 {
	if m.apStateRevisions == nil {
		m.apStateRevisions = map[string]uint64{}
	}
	m.apStateRevisions[id]++
	return m.apStateRevisions[id]
}
func (m *Manager) apStateSnapshotLocked() map[string]uint64 {
	out := make(map[string]uint64, len(m.apStateRevisions))
	for id, revision := range m.apStateRevisions {
		out[id] = revision
	}
	return out
}
func (m *Manager) notifyClientAPState(ap cweng.APStatus, revision uint64) {
	// Go's deliberate location-scoped reset includes retained rows; the
	// V4 async-wrapper pointer defect is documented in StationDB.
	// Validate the notification revision before mutating them: a delayed
	// offline notification must not reset a newer master state. Standby
	// alone is not the AP manager's Leave event for retained rows.
	if !ap.Online {
		m.mu.Lock()
		if current, ok := m.known[ap.ID]; ok && current.ConnectedAt.Equal(ap.ConnectedAt) && m.apStateRevisions[ap.ID] == revision {
			m.stationStatistics.DisconnectLocation(ap.ID, ap.ConnectedAt, 0, 0, time.Now())
		}
		m.mu.Unlock()
	}
	if m.clients != nil {
		m.clients.APStateRevision(ap.ID, ap.ConnectedAt, ap.ConfigurationActive(), time.Now(), ap.HasCapability(0) && !(ap.Encapsulated && ap.ProductType == 1), revision)
	}
}

// m.mu held. Snapshot collection cannot hold this mutex while taking AP
// session locks: inbound callbacks acquire them in the opposite order.
func (m *Manager) mergeAPSnapshotLocked(live []cweng.APStatus, revisions map[string]uint64) []apStateNotification {
	seen := make(map[string]bool, len(live))
	var notifications []apStateNotification
	for _, ap := range live {
		if m.removedAPStateLocked(ap) {
			continue
		}
		seen[ap.ID] = true
		if m.apStateRevisions[ap.ID] != revisions[ap.ID] {
			continue
		}
		ap = m.observedRadioFrequencyLocked(m.engine.RegionRFModelView(ap))
		if old, ok := m.known[ap.ID]; ok {
			if old.ConnectedAt.After(ap.ConnectedAt) && (!old.InventoryOnly || ap.InventoryOnly) {
				continue
			}
			m.expireMeshDiscoveryCAPLocked(old, ap)
			if !old.ConnectedAt.Equal(ap.ConnectedAt) {
				m.clearAPSessionLocked(ap.ID, old.ConnectedAt)
			}
			roleChanged := roamingRole(old) != roamingRole(ap) || old.MeshParent != ap.MeshParent
			if !old.ConnectedAt.Equal(ap.ConnectedAt) || old.ConfigurationActive() && !ap.ConfigurationActive() || roleChanged {
				m.invalidateMasterPolicyLocked(ap.ID)
			}
			if roleChanged && ap.ConfigurationActive() {
				m.wakeConfiguration()
				m.wakeWorkingChannels()
			}
		}
		prior, exists := m.known[ap.ID]
		m.updateLEDLifecycleLocked(prior, ap)
		revision := m.nextAPStateRevisionLocked(ap.ID)
		m.noteMeshRFLossLocked(prior, ap)
		m.known[ap.ID] = ap
		m.syncRegionMeshOrderLocked()
		m.noteWLANCAPChangeLocked(prior, ap)
		if !exists && ap.Online || exists && (prior.ConfigurationActive() != ap.ConfigurationActive() || !prior.ConnectedAt.Equal(ap.ConnectedAt)) {
			notifications = append(notifications, apStateNotification{ap, revision})
		}
	}
	for id, ap := range m.known {
		if seen[id] || m.apStateRevisions[id] != revisions[id] || !ap.Online {
			continue
		}
		ap.Online, ap.State = false, "OFFLINE"
		m.updateLEDLifecycleLocked(m.known[id], ap)
		m.expireMeshDiscoveryCAPLocked(m.known[id], ap)
		m.invalidateMasterPolicyLocked(id)
		m.known[id] = ap
		revision := m.nextAPStateRevisionLocked(id)
		m.event("ap.inventory_offline", "ap_id", id, "session", ap.ConnectedAt, "last_seen", ap.LastSeen)
		m.balance.ForgetAP(id)
		notifications = append(notifications, apStateNotification{ap, revision})
	}
	next := m.config
	rfChanged := m.prepareMeshRFFactsLocked(&next, cweng.APStatus{})
	if m.prepareWLANFactsLocked(&next, cweng.APStatus{}) || rfChanged {
		if err := m.saveAPEventConfig(next); err != nil {
			m.event("wlan.refresh_retry_failed", "source", "inventory_snapshot", "error", eventError(err))
		} else {
			m.wlanCAPEvents = nil
			m.meshRFFreeze = nil
			m.config.meshRFHold = nil
		}
	}
	return notifications
}

func (m *Manager) expireMeshDiscoveryCAPLocked(old, current cweng.APStatus) {
	oldRole, role := roamingRole(old), roamingRole(current)
	if oldRole >= 1 && oldRole <= 3 && (old.Online && !current.Online || !old.ConnectedAt.Equal(current.ConnectedAt) || role < 1 || role > 3) {
		m.dropMeshDiscoveryCAPLocked(old.ID)
	}
}
