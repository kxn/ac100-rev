package admin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"uacgo/cweng"
)

type vendorAPInventoryRow struct {
	APInventoryEntry
	role          string
	capID, peerID *uint32
}

func readVendorAPInventoryRow(r vendorRow, mac string) (vendorAPInventoryRow, error) {
	var row vendorAPInventoryRow
	row.MAC, row.role = mac, r.s("ap_role")
	row.NativeChecksum = &NativeAPChecksumState{Region: 255}
	for key, dst := range map[string]*uint8{"region_code": &row.NativeChecksum.Region, "ssid_mlo_support": &row.NativeChecksum.SSIDMLO} {
		if r.nulls[key] {
			return row, fmt.Errorf("NULL %s cannot be restored by the native callback", key)
		}
		if r.has(key) {
			*dst = uint8(r.n(key))
		}
	}
	if r.has("ap_role") && r.nulls["ap_role"] {
		return row, fmt.Errorf("NULL AP role cannot be restored by the native callback")
	}
	id, err := strconv.ParseUint(r.s("entry_id"), 10, 16)
	if err != nil || id == 0xffff {
		return row, fmt.Errorf("invalid AP entry ID")
	}
	row.EntryID, row.ModelID, row.HardwareVersion = uint32(id), uint32(r.n("model_id")), r.s("hardware_ver")
	// Native SQLite distinguishes NULL (no HDAP declaration) from empty
	// text (atoi("") == 0, a real peer ID). Do not use an empty-string test.
	for key, dst := range map[string]**uint32{"cap_id": &row.capID, "hdap_peer_id": &row.peerID} {
		raw := r.s(key)
		if !r.has(key) || r.nulls[key] {
			continue
		}
		if raw == "" {
			raw = "0"
		}
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 32)
		if err != nil {
			return row, fmt.Errorf("invalid stored %s", key)
		}
		value := uint32(uint16(n)) // original callback stores a ushort
		*dst = &value
	}
	return row, nil
}

func convertVendorAPInventory(rows []vendorAPInventoryRow, ids map[int]string, raw json.RawMessage) ([]APInventoryEntry, error) {
	var cache struct {
		Items []cweng.NegotiatedModel `json:"ap_item_list"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cache); err != nil {
			return nil, err
		}
	}
	models := map[uint32]string{}
	for _, model := range cache.Items {
		models[uint32(model.ID)] = model.APName
	}
	var entries []APInventoryEntry
	for _, row := range rows {
		entry := row.APInventoryEntry
		entry.Model = models[entry.ModelID]
		child := false
		// apmngr_db_str_to_role maps unknown text to ordinary role0.
		// Missing columns in historical Go converter inputs also use role0.
		switch row.role {
		case "cap":
			entry.MeshDevice = true
		case "cap_xvr", "vap":
			entry.MeshDevice, entry.ProductType = true, 3
		case "cap_router":
			entry.MeshDevice, entry.ProductType = true, 1
		case "re_ap":
			entry.MeshDevice, child = true, true
		case "re_router", "re_mesh2_router":
			entry.MeshDevice, entry.ProductType, child = true, 1, true
			entry.Encapsulated = row.role == "re_router"
		case "re_xvr":
			entry.MeshDevice, entry.ProductType, entry.Encapsulated, child = true, 3, true, true
		case "sensor":
			entry.ProductType = 2
		}
		if child {
			if row.capID == nil || *row.capID == 0xffff || ids[int(*row.capID)] == "" {
				return nil, fmt.Errorf("AP entry %d has an unresolved CAP identity", entry.EntryID)
			}
			entry.MeshParent = ids[int(*row.capID)]
		}
		if row.peerID != nil {
			if *row.peerID == 0xffff || ids[int(*row.peerID)] == "" {
				return nil, fmt.Errorf("HDAP entry %d has an unresolved peer identity", entry.EntryID)
			}
			entry.PeerMAC = ids[int(*row.peerID)]
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].EntryID < entries[j].EntryID })
	if err := validateAPInventory(entries); err != nil {
		return nil, fmt.Errorf("converted AP inventory: %w", err)
	}
	return entries, nil
}

func (v *VendorConversion) Backup() ConfigurationBackup {
	return ConfigurationBackup{Format: "go-ac-configuration", Schema: 1, Config: v.Config, APInventory: v.Inventory}
}

// WriteDirectory creates a new private offline output directory, never a
// running controller store. Both HTTP import and direct startup get the same
// configuration and identity metadata. No Engine or network socket is used.
func (v *VendorConversion) WriteDirectory(dir string) error {
	if err := validateConfig(v.Config); err != nil {
		return err
	}
	m := &Manager{identities: map[string]apIdentity{}, known: map[string]cweng.APStatus{}}
	identities, known, _, err := m.planAPRestoreLocked(v.Inventory)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	files := []struct {
		name string
		data any
	}{{"go-ac-configuration.json", v.Backup()}, {"conversion-report.json", v.Report}}
	if len(v.APDB) > 0 {
		files = append(files, struct {
			name string
			data any
		}{"apdb-nego.json", v.APDB})
	}
	for _, file := range files {
		if err := atomicJSON(filepath.Join(dir, file.name), file.data); err != nil {
			return err
		}
	}
	image := configurationRestoreImage{Schema: 1, Config: v.Config, Identities: identities, Known: known}
	if err := atomicJSON(filepath.Join(dir, configurationRestoreFile), image); err != nil {
		return err
	}
	return recoverConfigurationRestore(dir)
}
