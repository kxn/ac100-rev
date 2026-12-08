package cweng

import (
	"fmt"
	"strings"
)

// The model's regulatory list (private97) is independent of RRST's row
// applicability list. is_support_region_code@529fc8 checks the former.
type APDBRegion struct {
	Code     uint8  `json:"region_code"`
	Name     string `json:"region_name"`
	Channels string `json:"region_ch_lst"`
}

func ParseAPRegions(b []byte) ([]APDBRegion, error) {
	if len(b) == 0 {
		return nil, fmt.Errorf("apdb: short region list")
	}
	count := int(b[0])
	b = b[1:]
	regions := make([]APDBRegion, 0, count)
	for i := 0; i < count; i++ {
		if len(b) < 3 {
			return nil, fmt.Errorf("apdb: short region record")
		}
		code, names := b[0], int(b[1])
		if names > 64 || len(b) < 3+names {
			return nil, fmt.Errorf("apdb: invalid region name")
		}
		channels := int(b[2+names])
		if channels > 128 || len(b) < 3+names+channels {
			return nil, fmt.Errorf("apdb: invalid region channels")
		}
		regions = append(regions, APDBRegion{Code: code, Name: string(b[2 : 2+names]), Channels: string(b[3+names : 3+names+channels])})
		b = b[3+names+channels:]
	}
	if len(b) != 0 {
		return nil, fmt.Errorf("apdb: trailing region bytes")
	}
	return regions, nil
}

func (e *Engine) ModelSupportsRegion(ap APStatus, region uint8) bool {
	return e.apdb != nil && e.apdb.modelSupportsRegion(ap, region)
}

func (db *APDB) modelSupportsRegion(ap APStatus, region uint8) bool {
	db.reportMu.RLock()
	defer db.reportMu.RUnlock()
	has := func(regions []APDBRegion) bool {
		for _, r := range regions {
			if r.Code == region {
				return true
			}
		}
		return false
	}
	for _, fw := range []string{strings.ToLower(ap.FirmwareID), defaultAPFirmware} {
		for _, m := range db.reportedModels {
			if m.ID == ap.ModelID && m.Hardware == ap.HardwareVersion && m.Firmware == fw {
				return has(m.Regions)
			}
		}
	}
	for _, fw := range []string{ap.FirmwareID, defaultAPFirmware} {
		if m, ok := db.negotiatedModel(ap.ModelID, fw); ok {
			for _, h := range m.Models {
				if h.HWVer == ap.HardwareVersion {
					return has(h.Regions)
				}
			}
			return false
		}
	}
	for _, m := range db.Models() {
		if m.ID == uint64(ap.ModelID) {
			for _, h := range m.Models {
				if h.HWVer == ap.HardwareVersion {
					return has(h.Regions)
				}
			}
			return false
		}
	}
	return false
}
