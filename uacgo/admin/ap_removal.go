package admin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"uacgo/cweng"
)

func (m *Manager) apRemovalsPath() string {
	return filepath.Join(filepath.Dir(m.path), "ap-removals.json")
}

func (m *Manager) removedAPStateLocked(ap cweng.APStatus) bool {
	cutoff, removed := m.apRemovals[ap.ID]
	return removed && !ap.ConnectedAt.After(cutoff)
}

// Deletion is an inventory operation, not a permanent authorization denial.
// Persist the removed connection before touching the component stores. A
// crash between those writes replays the cleanup on startup; a newer Join's
// persisted identity connection protects its newly created configuration.
func (m *Manager) recoverAPRemovals() (map[string]bool, error) {
	m.apRemovals = map[string]time.Time{}
	b, err := os.ReadFile(m.apRemovalsPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m.apRemovals); err != nil {
		return nil, err
	}
	removed := map[string]bool{}
	for id, cutoff := range m.apRemovals {
		identity := m.identities[id]
		if identity.Connection.After(cutoff) || m.known[id].ConnectedAt.After(cutoff) {
			continue
		}
		removed[id] = true
		if err := m.engine.ForgetDesiredConfigChecksum(id); err != nil {
			return nil, err
		}
		delete(m.identities, id)
		delete(m.known, id)
	}
	if len(removed) != 0 {
		m.config = pruneRemovedAPConfig(m.config, removed)
		if err := errors.Join(atomicJSON(m.inventoryPath(), m.identities), atomicJSON(filepath.Join(filepath.Dir(m.path), "known-aps.json"), m.known)); err != nil {
			return nil, err
		}
	}
	return removed, nil
}

func pruneRemovedAPConfig(cfg Config, removed map[string]bool) Config {
	cfg.APRegionDB = cloneMap(cfg.APRegionDB)
	for id := range removed {
		delete(cfg.APRegionDB, id)
	}
	cfg.RegionRadios = slices.DeleteFunc(slices.Clone(cfg.RegionRadios), func(r RegionRadioState) bool { return removed[r.AP] })
	cfg.APManagementDB = cloneMap(cfg.APManagementDB)
	for id := range removed {
		delete(cfg.APManagementDB, id)
	}
	// Preserve global service/rule definitions, but delete AP-owned rows.
	// A formerly explicit target set must never become an all-AP wildcard.
	cfg.APProfiles = slices.DeleteFunc(slices.Clone(cfg.APProfiles), func(p APProfile) bool { return removed[p.AP] })
	cfg.Radios = slices.DeleteFunc(slices.Clone(cfg.Radios), func(r RadioSetting) bool { return removed[r.AP] })
	cfg.MeshRadioState = slices.DeleteFunc(slices.Clone(cfg.MeshRadioState), func(r MeshRadioState) bool { return removed[r.AP] })
	cfg.Services = slices.Clone(cfg.Services)
	for i := range cfg.Services {
		s := &cfg.Services[i]
		wasBound, wasTargeted := len(s.Bindings) != 0, len(s.APs) != 0
		s.Bindings = slices.DeleteFunc(slices.Clone(s.Bindings), func(b ServiceBinding) bool { return removed[b.AP] })
		s.APBindings = slices.DeleteFunc(slices.Clone(s.APBindings), func(b ServiceAPBinding) bool { return removed[b.AP] })
		s.BindingRefreshPending = slices.DeleteFunc(slices.Clone(s.BindingRefreshPending), func(p WLANRefreshTarget) bool { return p.AP != "" && removed[p.AP] })
		s.APs = slices.DeleteFunc(slices.Clone(s.APs), func(id string) bool { return removed[id] })
		if wasBound && len(s.Bindings) == 0 || wasTargeted && len(s.APs) == 0 && len(s.Groups) == 0 {
			s.BindingsExplicit = true
		}
	}
	if cfg.Mesh != nil && cfg.Mesh.Members != nil {
		p := *cfg.Mesh
		p.Members = slices.DeleteFunc(slices.Clone(p.Members), func(r MeshMemberPolicy) bool { return r.Allowed && (removed[r.MAC] || removed[r.Parent]) })
		cfg.Mesh = &p
	}
	cfg.EDCAState = cloneMap(cfg.EDCAState)
	for key := range cfg.EDCAState {
		for id := range removed {
			if strings.HasPrefix(key, id+"/") {
				delete(cfg.EDCAState, key)
			}
		}
	}
	return cfg
}

func cloneMap[K comparable, V any](src map[K]V) map[K]V {
	dst := make(map[K]V, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (m *Manager) dropRemovedRuntimeLocked(removed map[string]bool) {
	for id := range removed {
		for jobID, job := range m.meshJobs {
			if job.AP != id && !slices.Contains(job.MACs, id) {
				continue
			}
			if job.State == "sending" || job.State == "waiting_report" || job.State == "uncertain" {
				job.State, job.Error, job.Updated = "stopped", "AP inventory deleted", time.Now()
				m.meshJobs[jobID] = job
			}
		}
		delete(m.assignments, id)
		delete(m.telnetRuntime, id)
		delete(m.ledStates, id)
		m.wakeLEDTimersLocked()
		delete(m.owned, id)
		delete(m.pendingDeletes, id)
		delete(m.wlanDeleteEpochs, id)
		delete(m.wlanPackets, id)
		delete(m.multicastParamChanges, id)
		delete(m.multicastChanges, id)
		m.clearMulticastSessionEventsLocked(id, time.Time{})
		delete(m.multicastGroupFlights, id)
		delete(m.checksumTimers, id)
		delete(m.radioMasters, id)
		m.forgetAPTraversalLocked(id)
		delete(m.runtimeMasterResync, id)
		delete(m.runtimeMasterSerial, id)
		for key, flight := range m.runtimeControls {
			if flight.AP.ID == id {
				delete(m.runtimeControls, key)
			}
		}
		for key := range m.radioOperations {
			if key.AP == id {
				delete(m.radioOperations, key)
			}
		}
		for key := range m.radioFlights {
			if key.AP == id {
				delete(m.radioFlights, key)
			}
		}
		delete(m.checksumRequests, id)
		delete(m.checksumDirect, id)
		delete(m.checksumSources, id)
		m.wakeChecksumTimerLocked()
		delete(m.policyOwners, id)
		delete(m.meshMasterSnapshots, id)
		delete(m.meshWANDispatched, id)
		delete(m.meshCredentialVersions, id)
		delete(m.meshBackhaulVersions, id)
		delete(m.meshPasswordVersions, id)
		delete(m.meshLocalEdits, id)
		delete(m.roamJobs, id)
		delete(m.settled, id)
		delete(m.settling, id)
		for key := range m.applied {
			if strings.HasPrefix(key, id+"/") {
				delete(m.applied, key)
				delete(m.status, key)
			}
		}
		for key := range m.status {
			if strings.HasPrefix(key, id+"/") {
				delete(m.status, key)
			}
		}
		for key := range m.masterReplayVersions {
			if strings.HasPrefix(key, id+"/") {
				delete(m.masterReplayVersions, key)
			}
		}
	}
}

// Both inventoryMu and mu are held, in the same order as UpsertAP.
func (m *Manager) forgetMeshAPLocked(ap cweng.APStatus) error {
	if err := m.checkConfigurationRestore(); err != nil {
		return err
	}
	nextRemoval := cloneMap(m.apRemovals)
	cutoff := ap.ConnectedAt
	if epoch := m.identities[ap.ID].Connection; epoch.After(cutoff) {
		// A Join already registered another connection while this AP status
		// was stale. Leave its DB entry to its own lifecycle callback.
		return nil
	}
	if cutoff.IsZero() {
		cutoff = time.Now()
	}
	if nextRemoval[ap.ID].After(cutoff) {
		return nil
	}
	nextRemoval[ap.ID] = cutoff
	if err := atomicJSON(m.apRemovalsPath(), nextRemoval); err != nil {
		return err
	}
	m.apRemovals = nextRemoval
	if !m.engine.BeginAPDatabaseDelete(ap) {
		return nil
	}
	removed := map[string]bool{ap.ID: true}
	if m.config.Mesh != nil && m.config.Mesh.Members == nil {
		p := *m.config.Mesh
		p.Members = m.legacyMeshMembersLocked()
		m.config.Mesh = &p
	}
	m.clearAPSessionLocked(ap.ID, ap.ConnectedAt)
	m.invalidateMasterPolicyLocked(ap.ID)
	revision := m.nextAPStateRevisionLocked(ap.ID)
	m.stationStatistics.DisconnectLocation(ap.ID, ap.ConnectedAt, 0, 0, time.Now())
	if m.clients != nil {
		go m.clients.APStateRevision(ap.ID, ap.ConnectedAt, false, time.Now(), ap.HasCapability(0) && !(ap.Encapsulated && ap.ProductType == 1), revision)
	}
	delete(m.known, ap.ID)
	delete(m.wlanCAPEvents, ap.ID)
	delete(m.meshRFFreeze, ap.ID)
	m.config.meshRFHold = slices.DeleteFunc(slices.Clone(m.config.meshRFHold), func(s MeshRadioState) bool { return s.AP == ap.ID })
	delete(m.identities, ap.ID)
	m.config = pruneRemovedAPConfig(m.config, removed)
	m.config.Version++
	m.configurationGeneration++
	m.dropRemovedRuntimeLocked(removed)
	err := errors.Join(m.engine.ForgetDesiredConfigChecksum(ap.ID), atomicJSON(m.path, m.config), atomicJSON(m.inventoryPath(), m.identities), atomicJSON(filepath.Join(filepath.Dir(m.path), "known-aps.json"), m.known), m.saveWLANState(), atomicJSON(m.policyOwnerPath(), m.policyOwners), atomicJSON(m.meshJobsPath(), m.meshJobs))
	m.event("mesh.ap_database_deleted", "ap_id", ap.ID, "session", ap.ConnectedAt, "entry_id", ap.EntryID, "error", eventError(err))
	return err
}
