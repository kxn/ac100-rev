package cweng

import (
	"fmt"
	"slices"
	"strings"
)

// apdb_set_supprt_160m_to_radio writes radio3's 5 GHz MODEL metadata,
// including its alternate frequency. It is shared by APs using that exact
// resolved model/HW/FW item, rather than one connection's private51 snapshot.
func (db *APDB) regionModelKeyLocked(ap APStatus) string {
	for _, fw := range []string{strings.ToLower(ap.FirmwareID), defaultAPFirmware} {
		for _, model := range db.reportedModels {
			if model.ID == ap.ModelID && model.Hardware == ap.HardwareVersion && model.Firmware == fw {
				return fmt.Sprintf("reported/%d/%s/%s", ap.ModelID, ap.HardwareVersion, fw)
			}
		}
	}
	for _, entry := range db.Negotiated {
		if entry.ID != uint64(ap.ModelID) {
			continue
		}
		for _, f := range entry.FirmwareIDs {
			if strings.EqualFold(f.FirmwareID, ap.FirmwareID) {
				return fmt.Sprintf("negotiated/%d/%s/%d", ap.ModelID, ap.HardwareVersion, f.Index)
			}
		}
	}
	if ap.ModelID != 0 {
		return fmt.Sprintf("static/%d/%s", ap.ModelID, ap.HardwareVersion)
	}
	return fmt.Sprintf("static/0/%s/%s", ap.HardwareVersion, ap.Model)
}

func setRegion160(r RadioCapability, enabled bool) RadioCapability {
	r.Support160 = enabled
	r.Bandwidths = slices.DeleteFunc(slices.Clone(r.Bandwidths), func(v int) bool { return v == 5 })
	if enabled {
		r.Bandwidths = append(r.Bandwidths, 5)
	}
	return r
}

func (db *APDB) applyRegionRFModel(ap APStatus) APStatus {
	db.reportMu.RLock()
	value, exists := db.region160[db.regionModelKeyLocked(ap)]
	db.reportMu.RUnlock()
	if !exists {
		return ap
	}
	ap.Capabilities = slices.Clone(ap.Capabilities)
	for i, r := range ap.Capabilities {
		if r.RadioID != 3 {
			continue
		}
		if r.Band == "5 GHz" {
			r = setRegion160(r, value)
		}
		if r.Alternate != nil && r.Alternate.Band == "5 GHz" {
			alternate := setRegion160(*r.Alternate, value)
			r.Alternate = &alternate
		}
		ap.Capabilities[i] = r
	}
	return ap
}

func (e *Engine) RegionRFModelView(ap APStatus) APStatus {
	if e.apdb == nil {
		return ap
	}
	return e.apdb.applyRegionRFModel(ap)
}

func (e *Engine) SetModelRegion160(ap APStatus, enabled bool) {
	if e.apdb == nil {
		return
	}
	view, ok := e.ModelRadioView(ap, ap.HardwareVersion, ap.FirmwareID)
	if !ok {
		return
	}
	found := false
	for _, r := range view.Capabilities {
		if r.RadioID == 3 && (r.Band == "5 GHz" || r.Alternate != nil && r.Alternate.Band == "5 GHz") {
			found = true
		}
	}
	if !found {
		return
	}
	e.apdb.reportMu.Lock()
	if e.apdb.region160 == nil {
		e.apdb.region160 = map[string]bool{}
	}
	e.apdb.region160[e.apdb.regionModelKeyLocked(ap)] = enabled
	e.apdb.reportMu.Unlock()
}
