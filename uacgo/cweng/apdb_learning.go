package cweng

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"uacgo/capwap"
)

// Keep the original reported tree, including model-specific/alternate-radio
// fields. A firmware-specific report and its default FF firmware binding
// outlive CAPWAP sessions, as in _apdb_add_ap_to_item_list@602f3c.
type reportedModel struct {
	ID             uint32       `json:"id"`
	Hardware       string       `json:"hardware"`
	Firmware       string       `json:"firmware"`
	Info           []byte       `json:"info"`
	LinkageTable   []byte       `json:"role_table,omitempty"`
	LinkageControl []byte       `json:"role_control,omitempty"`
	Regions        []APDBRegion `json:"region_list,omitempty"`
}

const defaultAPFirmware = "ffffffffffffffffffffffffffffffff"

// uac_hash_update@5194d4. The final 1..3 bytes deliberately have no mix.
func apdbHash(b []byte, seed uint32) uint32 {
	v := seed + uint32(len(b))
	for len(b) >= 4 {
		v += binary.LittleEndian.Uint32(b)
		v = ^(v << 15) + v
		v = (v>>10 ^ v) * 9
		v = v>>6 ^ v
		v = ^(v << 11) + v
		v = v>>16 ^ v
		b = b[4:]
	}
	if len(b) == 3 {
		v += uint32(b[2]) << 16
	}
	if len(b) >= 2 {
		v ^= uint32(b[1]) << 8
	}
	if len(b) >= 1 {
		v += uint32(b[0])
	}
	return v
}

// Learning gates and header fields are from _apdb_pkt_manage@60ef1c.
func (db *APDB) learnPacket(req *capwap.ParsedPacket, b []byte) error {
	if len(b) < 16 {
		return fmt.Errorf("apdb: short negotiation header")
	}
	if b[0] > 1 || int(b[1]) != db.Vendor || binary.BigEndian.Uint32(b[8:]) & ^uint32(15) != 0 {
		return fmt.Errorf("apdb: unsupported version, vendor or flags")
	}
	c, err := ParseAPCapabilities(b)
	if err != nil {
		return err
	}
	if c.Model == "" || c.ProductType > 3 || len(c.Radios) > 8 {
		return fmt.Errorf("apdb: unsupported product/model/radio count")
	}
	for _, r := range c.Radios {
		for _, key := range []string{"1", "2", "3", "4"} {
			if _, ok := r.Raw[key]; !ok {
				return fmt.Errorf("apdb: missing mandatory radio subtype %s", key)
			}
		}
	}
	hardware := fmt.Sprintf("%d.%d", b[2], b[3])
	firmware := defaultAPFirmware
	if f, ok := firstPrivateElement(req, 0x5b); ok && len(f) >= 16 {
		firmware = hex.EncodeToString(f[:16])
	}
	id := binary.BigEndian.Uint32(b[4:])
	db.reportMu.Lock()
	defer db.reportMu.Unlock()
	if id == 0 {
		// Existing model name and hardware win before the bounded allocator.
		for _, m := range db.Models() {
			if m.APName == c.Model {
				for _, h := range m.Models {
					if h.HWVer == hardware {
						id = uint32(m.ID)
					}
				}
			}
		}
		for _, m := range db.reportedModels {
			if m.Hardware == hardware {
				if old, e := ParseAPCapabilities(m.Info); e == nil && old.Model == c.Model {
					id = m.ID
					break
				}
			}
		}
		if id == 0 {
			used := func(n uint32) bool {
				for _, m := range db.Models() {
					if m.ID == uint64(n) {
						return true
					}
				}
				for _, m := range db.Negotiated {
					if m.ID == uint64(n) {
						return true
					}
				}
				for _, m := range db.reportedModels {
					if m.ID == n {
						return true
					}
				}
				return false
			}
			hash := apdbHash([]byte{0, b[2], 0, b[3]}, apdbHash([]byte(c.Model), 0))
			if used(hash) {
				id = hash%100 + 1
			} else {
				for n := uint32(1); n <= 100; n++ {
					if !used(n) {
						id = n
						break
					}
				}
			}
			if id == 0 {
				return fmt.Errorf("apdb: negotiated model IDs exhausted")
			}
		}
	}
	for _, m := range db.reportedModels {
		if m.ID == id && m.Firmware == firmware {
			return nil
		}
	}
	next := append([]reportedModel(nil), db.reportedModels...)
	table, _ := firstPrivateElement(req, 0x7f)
	control, _ := firstPrivateElement(req, 0x90)
	if len(table) > 0 && len(control) > 0 {
		if _, err := ParseRadioLinkage(table, control); err != nil {
			return err
		}
	}
	entry := reportedModel{ID: id, Hardware: hardware, Firmware: firmware, Info: append([]byte(nil), b...), LinkageTable: append([]byte(nil), table...), LinkageControl: append([]byte(nil), control...)}
	if raw, ok := firstPrivateElement(req, 0x97); ok {
		entry.Regions, err = ParseAPRegions(raw)
		if err != nil {
			return err
		}
	}
	next = append(next, entry)
	hasDefault := firmware == defaultAPFirmware
	for _, m := range next {
		if m.ID == id && m.Firmware == defaultAPFirmware {
			hasDefault = true
		}
	}
	if !hasDefault {
		entry.Firmware = defaultAPFirmware
		next = append(next, entry)
	}
	sort.Slice(next, func(i, j int) bool {
		if next[i].ID != next[j].ID {
			return next[i].ID < next[j].ID
		}
		return next[i].Firmware < next[j].Firmware
	})
	if db.reportPath != "" {
		data, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(db.reportPath), ".apdb-reported-*")
		if err != nil {
			return err
		}
		name := f.Name()
		defer os.Remove(name)
		if _, err = f.Write(append(data, '\n')); err != nil {
			f.Close()
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
		if err = os.Rename(name, db.reportPath); err != nil {
			return err
		}
	}
	db.reportedModels = next
	return nil
}

func (db *APDB) resolveReported(ap *APEntry) bool {
	db.reportMu.RLock()
	defer db.reportMu.RUnlock()
	for _, fw := range []string{strings.ToLower(ap.FirmwareID), defaultAPFirmware} {
		for _, m := range db.reportedModels {
			if m.ID != ap.ModelID || m.Firmware != fw || m.Hardware != ap.HardwareVersion {
				continue
			}
			c, err := ParseAPCapabilities(m.Info)
			if err != nil {
				continue
			}
			if c.HardwareID != "" && ap.HardwareID != "" && !strings.EqualFold(c.HardwareID, ap.HardwareID) {
				continue
			}
			if len(ap.linkageTable) == 0 && len(ap.linkageControl) == 0 {
				ap.linkageTable = append([]byte(nil), m.LinkageTable...)
				ap.linkageControl = append([]byte(nil), m.LinkageControl...)
				refreshRadioLinkage(ap)
			}
			if len(ap.Capabilities) > 0 {
				return true
			}
			ap.HDAPModel, ap.hdapModelReported = c.HDAPModel, true
			ap.Model = c.Model
			ap.ProductType = c.ProductType
			ap.MeshDevice = c.MeshDevice
			ap.SupportTrunk = c.SupportTrunk
			ap.ExtWirePhys = c.ExtWirePhys
			ap.HardwareID = c.HardwareID
			ap.Capabilities = c.Radios
			for i := range ap.Capabilities {
				ap.Capabilities[i].Source = "negotiated-ap-report"
			}
			ap.finalizeRadioCapabilities()
			return true
		}
	}
	return false
}
