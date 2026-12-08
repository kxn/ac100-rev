package admin

import (
	"fmt"
	"slices"
	"sort"
	"uacgo/cweng"
)

type wlanCopySlot struct {
	Service string
	VLAN    int
}

// wserv_db_rd_entry_sync compares slots before consulting the service switch:
// an identical disabled service remains bound; a changed disabled row is not
// newly bound. This is independent of RF enable/disable.
func syncWLANCopySlots(source, target []wlanCopySlot, enabled map[string]bool) []wlanCopySlot {
	out := slices.Clone(target)
	for i := range out {
		if i >= len(source) {
			out[i] = wlanCopySlot{}
			continue
		}
		p := source[i]
		if p == target[i] {
			continue
		}
		out[i] = wlanCopySlot{}
		if p.Service != "" && enabled[p.Service] {
			out[i] = p
		}
	}
	return out
}

// role5 uses a shared enabled-service prefix on every radio, followed by the
// selected band's other enabled bindings. Prefix matches keep their old VLAN.
func syncRole5WLANCopySlots(source, target []wlanCopySlot, common []string, enabled map[string]bool) []wlanCopySlot {
	out := make([]wlanCopySlot, len(target))
	prefix := map[string]bool{}
	for i, id := range common {
		prefix[id] = true
		if i >= len(out) {
			continue
		}
		out[i] = wlanCopySlot{id, 0}
		if target[i].Service == id {
			out[i] = target[i]
		}
	}
	at := len(common)
	for _, p := range source {
		if at >= len(out) {
			break
		}
		if p.Service == "" || prefix[p.Service] || !enabled[p.Service] {
			continue
		}
		out[at] = p
		at++
	}
	return out
}

func wlanCopyCapacities(ap cweng.APStatus) (map[uint8]int, error) {
	out := map[uint8]int{}
	for _, c := range ap.Capabilities {
		if c.MaxSSID < 1 || c.MaxSSID > 16 {
			return nil, fmt.Errorf("AP %s 的射频 %d 未提供 WLAN 容量", ap.ID, c.RadioID)
		}
		out[c.RadioID] = c.MaxSSID
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("AP %s 未提供 WLAN 射频能力", ap.ID)
	}
	return out, nil
}

// The source is a DB snapshot, never guessed by allocating new source slots.
// Copied bindings already carry their intended slot even while a physical
// delete/commit is still completing. Other sources use persisted reservations.
func (m *Manager) wlanRowsForCopyLocked(cfg Config, ap cweng.APStatus, capacities map[uint8]int) map[uint8][]wlanCopySlot {
	rows := map[uint8][]wlanCopySlot{}
	for radio, count := range capacities {
		rows[radio] = make([]wlanCopySlot, count)
	}
	for _, s := range cfg.Services {
		if s.Deleting || !serviceTargets(s, ap.ID, cfg) {
			continue
		}
		selected := selectedServiceRadios(s, ap)
		for radio, slots := range rows {
			bound, vlan := binding(s, ap.ID, radio)
			if !bound || !selected[radio] {
				continue
			}
			slot := requestedWLAN(s, ap.ID, radio)
			if slot == 0 {
				slot = m.assignments[ap.ID][s.ID][radio]
			}
			if slot != 0 && int(slot) <= len(slots) {
				slots[slot-1] = wlanCopySlot{s.ID, vlan}
			}
		}
	}
	return rows
}

func (m *Manager) copyAPWLANBindingsLocked(cfg *Config, source, target cweng.APStatus) error {
	if len(cfg.Services) == 0 {
		return nil
	}
	srcCaps, err := wlanCopyCapacities(source)
	if err != nil {
		return err
	}
	dstCaps, err := wlanCopyCapacities(target)
	if err != nil {
		return err
	}
	src := m.wlanRowsForCopyLocked(*cfg, source, srcCaps)
	dst := m.wlanRowsForCopyLocked(*cfg, target, dstCaps)
	enabled := map[string]bool{}
	for _, s := range cfg.Services {
		enabled[s.ID] = s.Enabled && !s.Deleting
	}
	var common []string
	if roamingRole(target) == 5 {
		count := 0
		for _, c := range source.Capabilities {
			if c.Band == "2.4 GHz" || c.Band == "5 GHz" {
				count++
			}
		}
		for _, row := range src[1] {
			if row.Service == "" || !enabled[row.Service] {
				continue
			}
			present := true
			for radio := 1; radio <= count; radio++ {
				present = present && slices.ContainsFunc(src[uint8(radio)], func(r wlanCopySlot) bool { return r.Service == row.Service })
			}
			if present {
				common = append(common, row.Service)
			}
		}
	}
	for _, c := range target.Capabilities {
		sourceID := meshParentRadio(c, source, target)
		if c.Band != "2.4 GHz" && c.Band != "5 GHz" {
			sourceID = 0
		}
		if roamingRole(target) == 5 {
			dst[c.RadioID] = syncRole5WLANCopySlots(src[sourceID], dst[c.RadioID], common, enabled)
		} else {
			dst[c.RadioID] = syncWLANCopySlots(src[sourceID], dst[c.RadioID], enabled)
		}
	}
	setAPWLANRows(cfg, target.ID, dst)
	return nil
}

func setAPWLANRows(cfg *Config, ap string, dst map[uint8][]wlanCopySlot) {
	cfg.Services = slices.Clone(cfg.Services)
	radios := make([]int, 0, len(dst))
	for radio := range dst {
		radios = append(radios, int(radio))
	}
	sort.Ints(radios)
	for i := range cfg.Services {
		s := &cfg.Services[i]
		rows := []ServiceRadioBinding{}
		for _, radio := range radios {
			for slot, r := range dst[uint8(radio)] {
				if r.Service == s.ID {
					rows = append(rows, ServiceRadioBinding{uint8(radio), uint8(slot + 1), r.VLAN})
				}
			}
		}
		s.APBindings = slices.DeleteFunc(slices.Clone(s.APBindings), func(b ServiceAPBinding) bool { return b.AP == ap })
		s.APBindings = append(s.APBindings, ServiceAPBinding{ap, rows})
	}
}
