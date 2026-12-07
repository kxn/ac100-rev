package admin

import (
	"fmt"
	"sort"
	"uacgo/cweng"
)

func validateTemplateWLANBindings(rows []TemplateWLANBinding, services []Service) error {
	ids := map[string]bool{}
	for _, s := range services {
		ids[s.ID] = true
	}
	slots, radios := map[[2]uint8]bool{}, map[string]map[uint8]bool{}
	for _, r := range rows {
		k := [2]uint8{r.Radio, r.WLAN}
		if !ids[r.Service] || r.Radio < 1 || r.Radio > 31 || r.WLAN < 1 || r.WLAN > 16 || r.VLAN < 0 || r.VLAN > 4094 || slots[k] || radios[r.Service][r.Radio] {
			return fmt.Errorf("模板无线服务 / 射频 / WLAN / VLAN 绑定无效或重复")
		}
		slots[k] = true
		if radios[r.Service] == nil {
			radios[r.Service] = map[uint8]bool{}
		}
		radios[r.Service][r.Radio] = true
	}
	return nil
}

// _wserv_db_entry_auto_bind counts physical radios in ID order. On V4 an
// unrecognized band retains the preceding mask bit (initially bit0).
func nativeAutoBindingRadios(ap cweng.APStatus, mask uint16) map[uint8]bool {
	caps := append([]cweng.RadioCapability{}, ap.Capabilities...)
	sort.Slice(caps, func(i, j int) bool { return caps[i].RadioID < caps[j].RadioID })
	ranks := map[string]uint32{}
	bit := uint32(1)
	out := map[uint8]bool{}
	for _, c := range caps {
		switch c.Band {
		case "2.4 GHz":
			bit = uint32(1) << (ranks[c.Band] & 31)
			ranks[c.Band]++
		case "5 GHz":
			bit = (uint32(1) << (ranks[c.Band] & 31)) << 8
			ranks[c.Band]++
		}
		if uint16(bit)&mask != 0 {
			out[c.RadioID] = true
		}
	}
	return out
}

// Existing service bindings keep their slot but receive the default VLAN.
// A full radio skips a new binding; disabled services still occupy DB slots.
func autoBindWLANSlots(rows []wlanCopySlot, service string, vlan int) {
	for i, r := range rows {
		if r.Service == service {
			rows[i].VLAN = vlan
			return
		}
	}
	for i, r := range rows {
		if r.Service == "" {
			rows[i] = wlanCopySlot{service, vlan}
			return
		}
	}
}

// This is creation/firm processing, never a template overlay on reconnect.
func (m *Manager) initializeTemplateWLANsLocked(cfg *Config, ap cweng.APStatus, template string) error {
	var source *APTemplate
	for i := range cfg.Templates {
		if cfg.Templates[i].ID == template {
			source = &cfg.Templates[i]
			break
		}
	}
	if source == nil || source.WLANBindings == nil {
		return nil
	}
	capacities, err := wlanCopyCapacities(ap)
	if err != nil {
		return err
	}
	rows := m.wlanRowsForCopyLocked(*cfg, ap, capacities)
	// The parent RF gate skips inheritance entirely, preserving destination rows.
	for radio := range rows {
		enabled := true
		for _, r := range source.Options.Radios {
			if r.Radio == radio && r.Enabled != nil {
				enabled = *r.Enabled
				break
			}
		}
		if !enabled {
			continue
		}
		rows[radio] = make([]wlanCopySlot, capacities[radio])
		for _, r := range source.WLANBindings {
			if r.Radio != radio {
				continue
			}
			if int(r.WLAN) > len(rows[radio]) {
				return fmt.Errorf("模板 WLAN 编号超出 AP %s 的射频容量", ap.ID)
			}
			rows[radio][r.WLAN-1] = wlanCopySlot{r.Service, r.VLAN}
		}
	}
	for _, s := range cfg.Services {
		if s.AutoBindFrequencies == nil || s.Deleting {
			continue
		}
		for radio := range nativeAutoBindingRadios(ap, *s.AutoBindFrequencies) {
			autoBindWLANSlots(rows[radio], s.ID, serviceOptions(s).VLAN)
		}
	}
	setAPWLANRows(cfg, ap.ID, rows)
	return nil
}

func (m *Manager) initializeChildWLANsLocked(cfg *Config, ap cweng.APStatus) error {
	role := roamingRole(ap)
	if role != 4 && role != 5 && role != 6 && role != 8 {
		return nil
	}
	parent, ok := m.known[ap.MeshParent]
	if !ok {
		m.event("ap.wlan_initial_sync_unavailable", "ap_id", ap.ID, "parent", ap.MeshParent, "reason", "parent_unknown")
		return nil
	}
	// The native firm listener ignores a failed child sync rather than failing
	// AP registration. Keep that boundary distinct from HTTP copy validation.
	if err := m.copyAPWLANBindingsLocked(cfg, parent, ap); err != nil {
		m.event("ap.wlan_initial_sync_unavailable", "ap_id", ap.ID, "parent", parent.ID, "error", eventError(err))
	}
	return nil
}
