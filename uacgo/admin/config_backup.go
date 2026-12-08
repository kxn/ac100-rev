package admin

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"time"
	"uacgo/cweng"
)

// ConfigurationBackup keeps configuration separate from observations. Old
// schema-1 files without inventory still restore configuration alone.
type ConfigurationBackup struct {
	Format        string               `json:"format"`
	Schema        int                  `json:"schema"`
	Config        Config               `json:"config"`
	HDAPInventory []HDAPInventoryEntry `json:"hdap_inventory,omitempty"`
	APInventory   []APInventoryEntry   `json:"ap_inventory,omitempty"`
}

// APInventoryEntry contains persistent identity, not an AP session or
// telemetry. Names and all policy settings have one authority: Config.
type APInventoryEntry struct {
	NativeChecksum  *NativeAPChecksumState `json:"native_checksum,omitempty"`
	MAC             string                 `json:"mac"`
	EntryID         uint32                 `json:"entry_id"`
	PeerMAC         string                 `json:"peer_mac,omitempty"`
	ModelID         uint32                 `json:"model_id"`
	Model           string                 `json:"model,omitempty"`
	HardwareVersion string                 `json:"hardware_version,omitempty"`
	ProductType     uint8                  `json:"product_type"`
	MeshDevice      bool                   `json:"mesh_device,omitempty"`
	MeshParent      string                 `json:"mesh_parent,omitempty"`
	Encapsulated    bool                   `json:"encapsulated,omitempty"`
}

// Preserve the first paired-only schema-1 representation on import.
type HDAPInventoryEntry = APInventoryEntry

func (b ConfigurationBackup) inventory() ([]APInventoryEntry, error) {
	if len(b.HDAPInventory) > 0 && len(b.APInventory) > 0 {
		return nil, fmt.Errorf("备份不能同时指定两份 AP 库存")
	}
	if len(b.HDAPInventory) > 0 {
		for _, entry := range b.HDAPInventory {
			if entry.PeerMAC == "" {
				return nil, fmt.Errorf("旧 HDAP 库存缺少对端")
			}
		}
		return b.HDAPInventory, validateAPInventory(b.HDAPInventory)
	}
	return b.APInventory, validateAPInventory(b.APInventory)
}

// inventoryMu and mu held. Use the durable association even when a later
// observation has fewer fields than the paired creation snapshot.
func (m *Manager) apBackupLocked() ([]APInventoryEntry, error) {
	byID := map[uint32]string{}
	for mac, row := range m.identities {
		byID[row.ID] = mac
	}
	var out []APInventoryEntry
	for mac, row := range m.identities {
		ap := cweng.APStatus{}
		peerMAC := ""
		if row.HDAP != nil {
			ap = *row.HDAP
			if row.HDAP.HDAPPeerID == nil || byID[*row.HDAP.HDAPPeerID] == "" {
				return nil, fmt.Errorf("HDAP %s 缺少配对身份", mac)
			}
			peerMAC = byID[*row.HDAP.HDAPPeerID]
		}
		if observed, ok := m.known[mac]; ok {
			ap = observed
		}
		out = append(out, APInventoryEntry{NativeChecksum: m.regionForConfigLocked(cweng.APStatus{ID: mac, EntryID: row.ID}, m.config), MAC: mac, EntryID: row.ID, PeerMAC: peerMAC, ModelID: row.Model, Model: ap.Model, HardwareVersion: ap.HardwareVersion, ProductType: ap.ProductType, MeshDevice: ap.MeshDevice, MeshParent: ap.MeshParent, Encapsulated: ap.Encapsulated})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out, validateAPInventory(out)
}

func validateAPInventory(entries []APInventoryEntry) error {
	byMAC, used := map[string]APInventoryEntry{}, map[uint32]bool{}
	validMAC := func(s string) bool {
		mac, err := net.ParseMAC(s)
		return err == nil && len(mac) == 6 && mac.String() == s && mac[0]&1 == 0 && s != "00:00:00:00:00:00"
	}
	for _, entry := range entries {
		if !validMAC(entry.MAC) || entry.PeerMAC != "" && (!validMAC(entry.PeerMAC) || entry.MAC == entry.PeerMAC) || entry.EntryID >= 0xffff || entry.ProductType > 3 || entry.Encapsulated && entry.MeshParent == "" {
			return fmt.Errorf("AP 库存身份无效: %s", entry.MAC)
		}
		if entry.MeshParent != "" && (!validMAC(entry.MeshParent) || entry.MeshParent == entry.MAC) {
			return fmt.Errorf("AP 上联身份无效: %s", entry.MAC)
		}
		if _, exists := byMAC[entry.MAC]; exists || used[entry.EntryID] {
			return fmt.Errorf("AP 库存身份或编号重复: %s", entry.MAC)
		}
		byMAC[entry.MAC], used[entry.EntryID] = entry, true
	}
	for _, entry := range entries {
		if entry.PeerMAC == "" {
			continue
		}
		peer, ok := byMAC[entry.PeerMAC]
		// Association is independent of each entry's latest role/model.
		// One half may have rejoined under another CAP while its peer is
		// still offline with older metadata; do not invent a pair-wide role.
		if !ok || peer.PeerMAC != entry.MAC {
			return fmt.Errorf("HDAP 配对关系不完整: %s", entry.MAC)
		}
	}
	for _, entry := range entries {
		seen := map[string]bool{}
		for id := entry.MAC; id != ""; id = byMAC[id].MeshParent {
			if seen[id] {
				return fmt.Errorf("AP 上联关系成环: %s", entry.MAC)
			}
			seen[id] = true
		}
	}
	return nil
}

// inventoryMu and mu held. Keep every existing ID and connection generation;
// only imported, previously unknown identities may be assigned another ID.
func (m *Manager) planAPRestoreLocked(entries []APInventoryEntry) (map[string]apIdentity, map[string]cweng.APStatus, []cweng.APStatus, error) {
	if err := validateAPInventory(entries); err != nil {
		return nil, nil, nil, err
	}
	identities, known := cloneMap(m.identities), cloneMap(m.known)
	used, assigned := map[uint32]bool{}, map[string]uint32{}
	byID := map[uint32]string{}
	for mac, row := range identities {
		used[row.ID], byID[row.ID] = true, mac
	}
	for _, entry := range entries {
		if old, exists := identities[entry.MAC]; exists {
			oldPeer := ""
			if old.HDAP != nil {
				if old.HDAP.HDAPPeerID == nil {
					return nil, nil, nil, fmt.Errorf("HDAP %s 缺少对端编号", entry.MAC)
				}
				oldPeer = byID[*old.HDAP.HDAPPeerID]
			}
			if oldPeer != entry.PeerMAC || (old.HDAP != nil) != (entry.PeerMAC != "") || old.Model != entry.ModelID {
				return nil, nil, nil, fmt.Errorf("AP %s 与现有身份冲突", entry.MAC)
			}
			assigned[entry.MAC] = old.ID
			if entry.NativeChecksum != nil {
				old.NativeChecksum = clonePtr(entry.NativeChecksum)
				identities[entry.MAC] = old
			}
		}
	}
	// Reserve all nonconflicting source IDs before allocating replacements.
	for _, entry := range entries {
		if _, exists := assigned[entry.MAC]; !exists && !used[entry.EntryID] {
			assigned[entry.MAC], used[entry.EntryID] = entry.EntryID, true
		}
	}
	for _, entry := range entries {
		if _, exists := assigned[entry.MAC]; exists {
			continue
		}
		id := uint32(0)
		for used[id] && id < 0xffff {
			id++
		}
		if id == 0xffff {
			return nil, nil, nil, fmt.Errorf("没有可用的 AP 身份编号")
		}
		assigned[entry.MAC], used[id] = id, true
	}
	var added []cweng.APStatus
	for _, entry := range entries {
		if _, exists := identities[entry.MAC]; exists {
			continue // Preserve live transport metadata and offline generations too.
		}
		generation := time.Now()
		if cutoff := m.apRemovals[entry.MAC]; !generation.After(cutoff) {
			generation = cutoff.Add(time.Nanosecond)
		}
		ap := cweng.APStatus{ID: entry.MAC, MAC: entry.MAC, EntryID: assigned[entry.MAC], ModelID: entry.ModelID, Model: entry.Model, HardwareVersion: entry.HardwareVersion, ProductType: entry.ProductType, MeshDevice: entry.MeshDevice, MeshParent: entry.MeshParent, Encapsulated: entry.Encapsulated, ConnectedAt: generation, State: "OFFLINE", InventoryOnly: true}
		row := apIdentity{ID: ap.EntryID, Model: ap.ModelID, Connection: generation, NativeChecksum: clonePtr(entry.NativeChecksum)}
		if entry.PeerMAC != "" {
			peerID, baseID, direction := assigned[entry.PeerMAC], assigned[entry.MAC], uint32(1)
			if entry.MAC > entry.PeerMAC {
				baseID, direction = peerID, 2
			}
			ap.HDAPModel, ap.HDAPPairReported, ap.HDAPPeerMAC = true, true, entry.PeerMAC
			ap.HDAPPeerID, ap.HDAPBaseID, ap.HDAPDirection = &peerID, baseID, direction
			row.HDAP = &ap
		}
		identities[entry.MAC] = row
		known[entry.MAC] = ap
		added = append(added, ap)
	}
	// A partial import may refer to an existing parent that was absent
	// from the source image. Validate the merged graph as well.
	for _, ap := range added {
		seen := map[string]bool{}
		for id := ap.ID; id != ""; id = known[id].MeshParent {
			if seen[id] {
				return nil, nil, nil, fmt.Errorf("合并后 AP 上联关系成环: %s", ap.ID)
			}
			seen[id] = true
		}
	}
	return identities, known, added, nil
}

const configurationRestoreFile = "configuration-restore.json"

// The journal is a standalone storage guarantee, not an emulation of SQLite
// failures. Once written it must finish on startup before loading any state.
type configurationRestoreImage struct {
	Schema     int                       `json:"schema"`
	Config     Config                    `json:"config"`
	Identities map[string]apIdentity     `json:"identities"`
	Known      map[string]cweng.APStatus `json:"known"`
}

func recoverConfigurationRestore(dir string) error {
	path := filepath.Join(dir, configurationRestoreFile)
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var image configurationRestoreImage
	if err := json.Unmarshal(b, &image); err != nil {
		return err
	}
	if image.Schema != 1 || image.Identities == nil || image.Known == nil {
		return fmt.Errorf("invalid configuration restore journal")
	}
	for _, file := range []struct {
		name string
		data any
	}{{"ap-identities.json", image.Identities}, {"known-aps.json", image.Known}, {"controller.json", image.Config}} {
		if err := atomicJSON(filepath.Join(dir, file.name), file.data); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

// If fan-out failed, reject further configuration/identity mutations until
// startup completes the durable intent; never overwrite it with a newer save.
func (m *Manager) checkConfigurationRestore() error {
	_, err := os.Stat(filepath.Join(filepath.Dir(m.path), configurationRestoreFile))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("配置恢复尚未完成，需重新启动程序以完成持久化恢复")
}

func (m *Manager) restoreConfigurationLocked(next Config, entries []APInventoryEntry) error {
	if len(entries) == 0 {
		if err := m.saveManagementFrom(next, managementRestore); err != nil {
			return err
		}
		m.wlanCAPEvents = nil
		m.meshRFFreeze = nil
		return nil
	}
	identities, known, added, err := m.planAPRestoreLocked(entries)
	if err != nil {
		return err
	}
	prior := m.known
	next, _ = prepareStoredMeshSwitches(next, known)
	m.known = known // Validate the imported configuration against this inventory.
	commit := func(cfg Config) error {
		image := configurationRestoreImage{Schema: 1, Config: cfg, Identities: identities, Known: known}
		dir := filepath.Dir(m.path)
		if err := atomicJSON(filepath.Join(dir, configurationRestoreFile), image); err != nil {
			return err
		}
		return recoverConfigurationRestore(dir)
	}
	if err := m.saveManagementCommitFrom(next, managementRestore, commit); err != nil {
		m.known = prior
		return err
	}
	for id, row := range identities {
		if old, exists := m.identities[id]; exists && !reflect.DeepEqual(old.NativeChecksum, row.NativeChecksum) {
			m.invalidateMasterPolicyLocked(id)
			m.dirtyAPLocked(id)
			m.wakeConfiguration()
		}
	}
	m.identities = identities
	m.wlanCAPEvents = nil
	m.meshRFFreeze = nil
	// Existing sessions must not be restored as offline, nor assigned new IDs.
	m.engine.RestoreMeshInventory(added)
	return nil
}
