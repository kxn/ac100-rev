package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"time"
	"uacgo/cweng"
)

type apIdentity struct {
	NativeChecksum *NativeAPChecksumState `json:"native_checksum,omitempty"`
	ID             uint32                 `json:"entry_id"`
	Model          uint32                 `json:"model_id"`
	Connection     time.Time              `json:"connection,omitempty"`
	HDAP           *cweng.APStatus        `json:"hdap_snapshot,omitempty"`
	// Join 0x5b firmware identity is persisted with the inventory allocation
	// so a restart before the AP reaches RUN still sees the new firmware.
	FirmwareID      string   `json:"firmware_id,omitempty"`
	BlockedFirmware []string `json:"blocked_firmware_ids,omitempty"`
	VapParent       string   `json:"vap_parent,omitempty"`
}

func (m *Manager) inventoryPath() string {
	return filepath.Join(filepath.Dir(m.path), "ap-identities.json")
}
func (m *Manager) loadAPIdentities() error {
	m.identities = map[string]apIdentity{}
	b, err := os.ReadFile(m.inventoryPath())
	if err == nil {
		if err = json.Unmarshal(b, &m.identities); err != nil {
			return err
		}
		used := map[uint32]bool{}
		for _, row := range m.identities {
			if used[row.ID] {
				return fmt.Errorf("AP inventory has duplicate entry ID %d", row.ID)
			}
			used[row.ID] = true
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	// Migrate older observation-only inventories deterministically. Early Go
	// versions left EntryID zero on every AP; never keep those collisions.
	ids := make([]string, 0, len(m.known))
	for id := range m.known {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	used := map[uint32]bool{}
	for _, id := range ids {
		ap := m.known[id]
		n := ap.EntryID
		if used[n] {
			for n = 0; used[n]; n++ {
			}
		}
		used[n] = true
		m.identities[id] = apIdentity{ID: n, Model: ap.ModelID, Connection: ap.ConnectedAt}
		ap.EntryID = n
		m.known[id] = ap
	}
	if len(ids) > 0 {
		return atomicJSON(m.inventoryPath(), m.identities)
	}
	return nil
}

// UpsertAP implements cweng.APStore using the standalone inventory. Allocate
// and persist identity before acknowledging Join; retain it across reconnect.
// inventoryMu serializes registration, without holding Manager.mu across the
// initialization callback (which performs template/group configuration).
func (m *Manager) UpsertAP(ap *cweng.APEntry, initialize func(bool) error) error {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	return m.upsertAPLocked(ap, initialize)
}

func (m *Manager) upsertAPLocked(ap *cweng.APEntry, initialize func(bool) error) error {
	if err := m.checkConfigurationRestore(); err != nil {
		return err
	}
	id := ap.MAC
	if id == "" {
		id = ap.Serial
	}
	if id == "" {
		return fmt.Errorf("AP inventory requires an identity")
	}
	old, exists := m.identities[id]
	row := old
	if !exists {
		// apmngr_db_entry_init clears SSID MLO support and sets region FF.
		row.NativeChecksum = &NativeAPChecksumState{Region: 255}
	} else {
		row.NativeChecksum = clonePtr(old.NativeChecksum)
	}
	if row.NativeChecksum != nil && ap.SSIDMLOJoinUpdate() {
		row.NativeChecksum.SSIDMLO = 1
	}
	row.Connection = ap.ConnectionTime
	if row.Connection.IsZero() {
		row.Connection = time.Now()
	}
	if cutoff, removed := m.apRemovals[id]; removed && !row.Connection.After(cutoff) {
		return fmt.Errorf("AP registration belongs to a deleted connection")
	}
	if !exists {
		used := map[uint32]bool{}
		for _, r := range m.identities {
			used[r.ID] = true
		}
		for used[row.ID] {
			row.ID++
		}
	}
	ap.EntryID = row.ID
	if exists && ap.ModelID == 0 {
		ap.ModelID = row.Model
	}
	if initialize != nil {
		if err := initialize(!exists); err != nil {
			return err
		}
	}
	row.Model = ap.ModelID
	if ap.FirmwareID != "" {
		row.FirmwareID = ap.FirmwareID
		row.BlockedFirmware = append([]string(nil), ap.BlockedFirmware...)
	}
	if ap.VapParent != "" {
		row.VapParent = ap.VapParent
	}
	if ap.HDAPPeerID != nil {
		snapshot := ap.OfflineStatus()
		row.HDAP = &snapshot
	}
	next := make(map[string]apIdentity, len(m.identities)+1)
	for id, r := range m.identities {
		next[id] = r
	}
	next[id] = row
	if err := atomicJSON(m.inventoryPath(), next); err != nil {
		return err
	}
	m.mu.Lock()
	m.identities = next
	// Original Join recomputes from the current DB after connect/firm. A
	// previous JCS deletion's intermediate source is not inherited by Join.
	delete(m.checksumSources, id)
	if exists && !reflect.DeepEqual(old.NativeChecksum, row.NativeChecksum) {
		m.invalidateMasterPolicyLocked(id)
		m.dirtyAPLocked(id)
		m.wakeConfiguration()
	}
	if _, known := m.known[id]; !known {
		m.known[id] = cweng.APStatus{ID: id, MAC: ap.MAC, Serial: ap.Serial, EntryID: ap.EntryID, ModelID: ap.ModelID, Model: ap.Model, HardwareVersion: ap.HardwareVersion, ProductType: ap.ProductType, MeshDevice: ap.MeshDevice, GeneralCapabilities: ap.GeneralCapabilities, MeshParent: ap.MeshParent, ConnectedAt: row.Connection, State: "OFFLINE"}
	}
	m.config.APRegionDB = cloneMap(m.config.APRegionDB)
	m.seedRegionDBLocked(&m.config)
	knownErr := atomicJSON(filepath.Join(filepath.Dir(m.path), "known-aps.json"), m.known)
	// 556c24: after Join's connect/firm updates, native checksum_update(...,0)
	// refreshes the expected DB before later master/checksum reports arrive.
	fresh := m.observedRadioFrequencyLocked(ap.OfflineStatus())
	if m.engine != nil && fresh.SupportsConfigurationChecksum() {
		if db, err := m.nativeConfigurationDatabaseLocked(fresh, m.config); err == nil {
			knownErr = errors.Join(knownErr, m.engine.SetDesiredConfigChecksum(id, db.Checksum()))
			m.event("configuration.checksum_source", "ap_id", id, "format", "native-v4", "phase", "join")
		} else {
			m.event("configuration.checksum_join_deferred", "ap_id", id, "unresolved_source", err.Error())
		}
	}
	m.mu.Unlock()
	return knownErr
}

// Discovery can create the original AP entry before a CAPWAP session exists.
// A later Join reuses that entry and cannot apply the model template twice.
func (m *Manager) registerDiscoveryAP(ap cweng.APStatus) error {
	// 557ee0 creates authorization entries only for root CAP-XVR/router
	// roles 2/3. Ordinary APs and forwarded children are first registered
	// at Join; Discovery must not apply their model template early.
	role := roamingRole(ap)
	if role != 2 && role != 3 {
		return nil
	}
	entry := &cweng.APEntry{MAC: ap.MAC, Serial: ap.Serial, ModelID: ap.ModelID, Model: ap.Model, HardwareVersion: ap.HardwareVersion, Name: ap.Name, ProductType: ap.ProductType, MeshParent: ap.MeshParent}
	err := m.UpsertAP(entry, func(first bool) error {
		// Native Discovery's HDAP creation call has a zero peer MAC;
		// it cannot invent the pair advertised later by a full Join.
		if first && ap.HDAPModel {
			return fmt.Errorf("HDAP Discovery has no peer declaration for creation")
		}
		ap.EntryID = entry.EntryID
		return m.registerAPJoin(ap, first)
	})
	if err != nil {
		return err
	}
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	row, exists := m.identities[ap.ID]
	if !exists {
		return nil // a later inventory deletion won the registration gap
	}
	if row.HDAP != nil {
		ap.HDAPPeerID, ap.HDAPBaseID = row.HDAP.HDAPPeerID, row.HDAP.HDAPBaseID
	}
	existing := m.known[ap.ID]
	if !existing.Online {
		ap.EntryID = entry.EntryID
		// Discovery is not an authenticated session or an online transition.
		m.known[ap.ID] = ap
	}
	return nil
}
