package admin

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"time"
	"uacgo/cweng"
)

// ConfigurationBackup keeps configuration separate from observations. Old
// schema-1 files without HDAPInventory still restore configuration alone.
type ConfigurationBackup struct {
	Format        string               `json:"format"`
	Schema        int                  `json:"schema"`
	Config        Config               `json:"config"`
	HDAPInventory []HDAPInventoryEntry `json:"hdap_inventory,omitempty"`
}

// HDAPInventoryEntry contains persistent identity, not an AP session or
// telemetry. Names and all policy settings have one authority: Config.
type HDAPInventoryEntry struct {
	MAC             string `json:"mac"`
	EntryID         uint32 `json:"entry_id"`
	PeerMAC         string `json:"peer_mac"`
	ModelID         uint32 `json:"model_id"`
	Model           string `json:"model,omitempty"`
	HardwareVersion string `json:"hardware_version,omitempty"`
	ProductType     uint8  `json:"product_type"`
	MeshDevice      bool   `json:"mesh_device,omitempty"`
	MeshParent      string `json:"mesh_parent,omitempty"`
	Encapsulated    bool   `json:"encapsulated,omitempty"`
}

// inventoryMu and mu held. Use the durable association even when a later
// observation has fewer fields than the paired creation snapshot.
func (m *Manager) hdapBackupLocked() ([]HDAPInventoryEntry, error) {
	byID := map[uint32]string{}
	for mac, row := range m.identities {
		byID[row.ID] = mac
	}
	var out []HDAPInventoryEntry
	for mac, row := range m.identities {
		if row.HDAP == nil {
			continue
		}
		ap := *row.HDAP
		if observed, ok := m.known[mac]; ok {
			ap = observed
		}
		if row.HDAP.HDAPPeerID == nil {
			return nil, fmt.Errorf("HDAP %s 缺少配对编号", mac)
		}
		out = append(out, HDAPInventoryEntry{MAC: mac, EntryID: row.ID, PeerMAC: byID[*row.HDAP.HDAPPeerID], ModelID: row.Model, Model: ap.Model, HardwareVersion: ap.HardwareVersion, ProductType: ap.ProductType, MeshDevice: ap.MeshDevice, MeshParent: ap.MeshParent, Encapsulated: ap.Encapsulated})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out, validateHDAPInventory(out)
}

func validateHDAPInventory(entries []HDAPInventoryEntry) error {
	byMAC, used := map[string]HDAPInventoryEntry{}, map[uint32]bool{}
	validMAC := func(s string) bool {
		mac, err := net.ParseMAC(s)
		return err == nil && len(mac) == 6 && mac.String() == s && mac[0]&1 == 0 && s != "00:00:00:00:00:00"
	}
	for _, entry := range entries {
		if !validMAC(entry.MAC) || !validMAC(entry.PeerMAC) || entry.MAC == entry.PeerMAC || entry.EntryID >= 0xffff || entry.ProductType > 3 || entry.Encapsulated && entry.MeshParent == "" {
			return fmt.Errorf("HDAP 配对身份无效: %s", entry.MAC)
		}
		if entry.MeshParent != "" && (!validMAC(entry.MeshParent) || entry.MeshParent == entry.MAC || entry.MeshParent == entry.PeerMAC) {
			return fmt.Errorf("HDAP 上联身份无效: %s", entry.MAC)
		}
		if _, exists := byMAC[entry.MAC]; exists || used[entry.EntryID] {
			return fmt.Errorf("HDAP 配对身份或编号重复: %s", entry.MAC)
		}
		byMAC[entry.MAC], used[entry.EntryID] = entry, true
	}
	for _, entry := range entries {
		peer, ok := byMAC[entry.PeerMAC]
		// Association is independent of each entry's latest role/model.
		// One half may have rejoined under another CAP while its peer is
		// still offline with older metadata; do not invent a pair-wide role.
		if !ok || peer.PeerMAC != entry.MAC {
			return fmt.Errorf("HDAP 配对关系不完整: %s", entry.MAC)
		}
	}
	return nil
}

// inventoryMu and mu held. Keep every existing ID and connection generation;
// only imported, previously unknown identities may be assigned another ID.
func (m *Manager) planHDAPRestoreLocked(entries []HDAPInventoryEntry) (map[string]apIdentity, map[string]cweng.APStatus, []cweng.APStatus, error) {
	if err := validateHDAPInventory(entries); err != nil {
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
			if old.HDAP == nil || old.HDAP.HDAPPeerID == nil || byID[*old.HDAP.HDAPPeerID] != entry.PeerMAC || old.Model != entry.ModelID {
				return nil, nil, nil, fmt.Errorf("HDAP %s 与现有身份冲突", entry.MAC)
			}
			assigned[entry.MAC] = old.ID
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
			return nil, nil, nil, fmt.Errorf("没有可用的 HDAP 身份编号")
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
		peerID, baseID, direction := assigned[entry.PeerMAC], assigned[entry.MAC], uint32(1)
		if entry.MAC > entry.PeerMAC {
			baseID, direction = peerID, 2
		}
		ap := cweng.APStatus{ID: entry.MAC, MAC: entry.MAC, EntryID: assigned[entry.MAC], ModelID: entry.ModelID, Model: entry.Model, HardwareVersion: entry.HardwareVersion, ProductType: entry.ProductType, MeshDevice: entry.MeshDevice, MeshParent: entry.MeshParent, Encapsulated: entry.Encapsulated, HDAPModel: true, HDAPPairReported: true, HDAPPeerMAC: entry.PeerMAC, HDAPPeerID: &peerID, HDAPBaseID: baseID, HDAPDirection: direction, ConnectedAt: generation, State: "OFFLINE"}
		identities[entry.MAC] = apIdentity{ID: ap.EntryID, Model: ap.ModelID, Connection: generation, HDAP: &ap}
		known[entry.MAC] = ap
		added = append(added, ap)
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

func (m *Manager) restoreConfigurationLocked(next Config, entries []HDAPInventoryEntry) error {
	if len(entries) == 0 {
		return m.saveManagementFrom(next, managementRestore)
	}
	identities, known, added, err := m.planHDAPRestoreLocked(entries)
	if err != nil {
		return err
	}
	prior := m.known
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
	m.identities = identities
	// Existing sessions must not be restored as offline, nor assigned new IDs.
	m.engine.RestoreMeshInventory(added)
	return nil
}
