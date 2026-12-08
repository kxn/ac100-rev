package admin

import (
	"fmt"
	"uacgo/cweng"
)

// apmngr_region_code_send@52ba70: resolve the live CAP at the region
// stage, validate its byte against the child's model, persist before send.
// Earlier base/log/telnet submission failures never reach this DB write.
// inventoryMu and mu held; recipient/master/cap65 selection already passed.
func (m *Manager) masterRegionLocked(ap cweng.APStatus, o APOptions) (uint8, error) {
	state := m.identities[ap.ID].NativeChecksum
	var region uint8
	if state != nil {
		region = state.Region
	} else if o.RegionCode == nil {
		return 0, fmt.Errorf("AP %s lacks retained region database state", ap.ID)
	}
	if o.RegionCode != nil {
		region = *o.RegionCode
	}
	role := roamingRole(ap)
	if role == 4 || role == 5 || role == 6 || role == 8 {
		parent, found := m.known[normalizeMAC(ap.MeshParent)]
		if !found {
			parent, found = m.known[ap.MeshParent]
		}
		if !found {
			return 0, fmt.Errorf("AP %s region callback lacks CAP %s", ap.ID, ap.MeshParent)
		}
		if parent.HasCapability(65) {
			parentState := m.identities[parent.ID].NativeChecksum
			if parentState == nil {
				return 0, fmt.Errorf("CAP %s lacks retained region database state", parent.ID)
			}
			next := parentState.Region
			if !m.engine.ModelSupportsRegion(ap, next) {
				next = 0
			}
			if err := m.retainNativeRegionLocked(ap, next, false); err != nil {
				return 0, err
			}
			// 52bcac reloads s1 from the SOURCE SNAPSHOT at sp+0x8a1,
			// not from the DB setter's new byte. Preserve this native quirk:
			// this send uses the old child region, the next master sees new.
			if state != nil {
				return state.Region, nil
			}
			return region, nil
		}
	}
	if o.RegionCode != nil {
		if err := m.retainNativeRegionLocked(ap, region, true); err != nil {
			return 0, err
		}
	}
	return region, nil
}
