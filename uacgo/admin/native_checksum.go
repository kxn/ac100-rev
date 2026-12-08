package admin

import (
	"fmt"
	"sort"
	"uacgo/cweng"
)

// These are AP DB bytes, independent of the capabilities reported by the
// current connection. In particular, Join only ever sets SSIDMLO to one.
type NativeAPChecksumState struct {
	Region  uint8 `json:"region"`
	SSIDMLO uint8 `json:"ssid_mlo"`
}

// m.inventoryMu and m.mu held. Consume retained DB profiles, before the
// capability-filtered RF/WLAN wire views discard source fields. Unknown bytes
// are errors, never an implicitly zeroed record or a packet-derived checksum.
func (m *Manager) nativeConfigurationDatabaseLocked(ap cweng.APStatus, cfg Config) (cweng.V4ChecksumDatabase, error) {
	db := cweng.V4ChecksumDatabase{
		Role: uint32(roamingRole(ap)), Capability43: ap.HasCapability(43),
		Capability63: ap.HasCapability(63), Capability65: ap.HasCapability(65),
		Rates: nativeRateChecksum(effectiveRatePolicy(cfg, ap)),
	}
	state := m.regionForConfigLocked(ap, cfg)
	if db.Role != 5 {
		if state == nil {
			return db, fmt.Errorf("AP lacks retained region/SSID MLO database state")
		}
		db.SSIDMLO, db.Region = state.SSIDMLO == 1, state.Region
	}
	byRadio := map[uint8]RadioSetting{}
	for _, r := range inheritedRadioSettings(cfg, ap.ID) {
		r = retainedMeshRadio(meshRadioStates(cfg), r, ap)
		// Only these two bytes/words are changed by region linkage;
		// preserve the rest of the unfiltered native checksum profile.
		for _, row := range cfg.RegionRadios {
			if row.AP == ap.ID && row.EntryID == ap.EntryID && row.Radio == r.Radio && row.Baseline == regionRadioBaseline(cfg, ap, r.Radio) {
				r = cloneRadio(r)
				if row.Enabled != nil {
					r.Enabled = clonePtr(row.Enabled)
				}
				if !row.Common {
					continue
				}
				ch := max(0, row.Channel)
				r.Channel = &ch
				setNativeRFChannel(&r, row.Channel)
				r.NativeRF.put(10, byte(row.Bandwidth))
				if r.Advanced != nil {
					r.Advanced.Bandwidth = row.Bandwidth
				}
				if r.Bandwidth != nil {
					*r.Bandwidth = row.Bandwidth
				}
			}
		}
		byRadio[r.Radio] = r
	}
	if len(ap.Capabilities) == 0 {
		return db, fmt.Errorf("AP lacks its native model radio list")
	}
	enabled := map[uint8]bool{}
	for _, c := range ap.Capabilities {
		r, ok := byRadio[c.RadioID]
		if !ok || r.Enabled == nil {
			return db, fmt.Errorf("radio %d lacks its native database profile", c.RadioID)
		}
		if !*r.Enabled {
			// The native iterator excludes disabled RF before reading its
			// common block; missing unused source bytes cannot fail the AP.
			continue
		}
		projected, err := nativeRFChecksumRadio(r, ap, c)
		if err != nil {
			return db, err
		}
		enabled[r.Radio] = true
		db.Radios = append(db.Radios, projected)
	}
	if db.Role == 5 {
		return db, nil
	}
	for _, service := range cfg.Services {
		if service.Deleting || !serviceTargets(service, ap.ID, cfg) || !db.Capability63 && !service.Enabled {
			continue
		}
		selected := selectedServiceRadios(service, ap)
		var bindings []cweng.V4ChecksumBinding
		for radio := range enabled {
			bound, vlan := binding(service, ap.ID, radio)
			if !selected[radio] || !bound {
				continue
			}
			slot := m.assignments[ap.ID][service.ID][radio]
			wanted := requestedWLAN(service, ap.ID, radio)
			if wanted != 0 {
				// A concrete AP binding is already a native DB row. AP cache ownership
				// and whether its ADD has been sent do not change this checksum input.
				slot = wanted
			}

			if slot == 0 {
				if service.Enabled {
					return db, fmt.Errorf("service %s radio %d has no staged native binding", service.ID, radio)
				}
				return db, fmt.Errorf("disabled service %s radio %d lacks retained binding history", service.ID, radio)
			}
			bindings = append(bindings, cweng.V4ChecksumBinding{Radio: radio, Slot: slot, Service: len(db.Services), VLAN: uint16(vlan)})
		}
		if len(bindings) == 0 {
			continue
		}
		record, err := nativeWLANChecksumService(service, db.Capability43, db.SSIDMLO)
		if err != nil {
			return db, err
		}
		db.Services = append(db.Services, record)
		db.Bindings = append(db.Bindings, bindings...)
	}
	sort.Slice(db.Bindings, func(i, j int) bool {
		if db.Bindings[i].Radio != db.Bindings[j].Radio {
			return db.Bindings[i].Radio < db.Bindings[j].Radio
		}
		return db.Bindings[i].Slot < db.Bindings[j].Slot
	})
	if db.Capability43 {
		var err error
		db.IPs, err = nativeIPChecksumTable(cfg.MulticastGroups)
		if err != nil {
			return db, err
		}
	}
	return db, nil
}

func (m *Manager) nativeConfigurationChecksum(ap cweng.APStatus, cfg Config) ([16]byte, error) {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.nativeConfigurationDatabaseLocked(ap, cfg)
	if err != nil {
		return [16]byte{}, err
	}
	return db.Checksum(), nil
}

// A later removal of a Go override does not send a region reset. Retain the
// last explicit DB write, rather than resurrecting the byte from the backup.
// Lock order matches inventory registration and configuration restore.
func (m *Manager) retainNativeRegion(ap cweng.APStatus, generation uint64, region uint8) error {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return fmt.Errorf("AP master callback superseded")
	}
	return m.retainNativeRegionLocked(ap, region, true)
}

// inventoryMu and mu held. Master parent selection only writes the DB;
// the editor separately updates the checksum source and arms its timer.
func (m *Manager) retainNativeRegionLocked(ap cweng.APStatus, region uint8, checksum bool) error {
	row, exists := m.identities[ap.ID]
	if !exists || row.NativeChecksum == nil {
		return nil
	}
	if row.NativeChecksum.Region == region {
		m.persistRegionDBMirrorLocked(ap, region)
		return nil
	}
	if err := m.checkConfigurationRestore(); err != nil {
		return err
	}
	row.NativeChecksum = clonePtr(row.NativeChecksum)
	row.NativeChecksum.Region = region
	next := cloneMap(m.identities)
	next[ap.ID] = row
	if err := atomicJSON(m.inventoryPath(), next); err != nil {
		if !checksum {
			// The native setter changes memory before SQL notification;
			// region_code_send ignores its return. A failed persistence
			// enqueue must not undo the DB byte or suppress this send.
			m.identities = next
			m.persistRegionDBMirrorLocked(ap, region)
			m.event("ap.region_persist_failed", "ap_id", ap.ID, "region", region, "error", err.Error())
			return nil
		}
		return err
	}
	m.identities = next
	m.persistRegionDBMirrorLocked(ap, region)
	if checksum {
		m.replaceActiveChecksumSourceLocked(ap.ID)
		m.requestChecksumTimerLocked(ap)
	}
	return nil
}
