package admin

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"uacgo/cweng"
)

func radioBandCode(band string) int {
	switch band {
	case "2.4 GHz":
		return 0
	case "5 GHz":
		return 1
	}
	return -1
}

// AP reports describe model profiles, not the controller's retained RD band.
// Polls/reconnects must not silently undo the selected profile. This projection
// does not itself emit a frequency-change callback: Join/model facts use their
// own listeners in the original controller.
func radioFrequencyAP(cfg Config, ap cweng.APStatus) (cweng.APStatus, error) {
	wanted := map[uint8]int{}
	for _, r := range inheritedRadioSettings(cfg, ap.ID) {
		if r.Frequency != nil {
			wanted[r.Radio] = *r.Frequency
		}
	}
	for _, c := range ap.Capabilities {
		band := c.DefaultBand
		if code, ok := wanted[c.RadioID]; ok {
			delete(wanted, c.RadioID)
			if code < 0 || code > 1 {
				return ap, fmt.Errorf("射频频段必须为 0（2.4 GHz）或 1（5 GHz）")
			}
			band = []string{"2.4 GHz", "5 GHz"}[code]
		}
		if band == "" {
			continue
		}
		next, ok := ap.WithRadioBand(c.RadioID, band)
		if !ok {
			return ap, fmt.Errorf("AP %s 的射频 %d 未提供 %s 频段能力", ap.ID, c.RadioID, band)
		}
		ap = next
	}
	if len(wanted) > 0 && (len(ap.Capabilities) > 0 || ap.Radios > 0) {
		return ap, fmt.Errorf("AP %s 未声明需要切换频段的射频", ap.ID)
	}
	return ap, nil
}

func (m *Manager) observedRadioFrequencyLocked(ap cweng.APStatus) cweng.APStatus {
	view, err := radioFrequencyAP(m.config, ap)
	if err != nil {
		m.event("ap.radio_frequency_unavailable", "ap_id", ap.ID, "error", eventError(err))
		return ap
	}
	return view
}

// Stage the accepted RF database view and its WLAN listener before validation
// and persistence. The caller publishes this inventory only on a durable save.
// Restore already contains the saved WLAN DB; it must not replay edit callbacks.
func (m *Manager) prepareRadioFrequenciesLocked(cfg Config, source managementWrite) (Config, map[string]cweng.APStatus, error) {
	known := maps.Clone(m.known)
	ids := slices.Sorted(maps.Keys(known))
	for _, id := range ids {
		ap := known[id]
		view, err := radioFrequencyAP(cfg, ap)
		if err != nil {
			return cfg, nil, err
		}
		known[id] = view
	}
	cfg.meshInventory = known
	if source != managementUser {
		// Join/model/reset and restore have separate registered listeners;
		// changing their capability view is not a Web RF edit callback.
		return cfg, known, nil
	}
	// The bulk RF editor stores each RD and invokes callback2 inside its
	// radio loop. Descendants must see that intermediate CAP state, not all
	// requested frequencies at once (disabled identical rows can be lost).
	current := maps.Clone(m.known)
	for _, id := range ids {
		old, ap := current[id], known[id]
		caps := slices.Clone(ap.Capabilities)
		sort.Slice(caps, func(i, j int) bool { return caps[i].RadioID < caps[j].RadioID })
		for _, c := range caps {
			for _, previous := range old.Capabilities {
				if previous.RadioID == c.RadioID && previous.Band != c.Band {
					step, ok := old.WithRadioBand(c.RadioID, c.Band)
					if !ok {
						return cfg, nil, fmt.Errorf("AP %s 的中间频段能力不可用", id)
					}
					current[id] = step
					if err := m.frequencyWLANsLocked(&cfg, old, step, c.RadioID, current); err != nil {
						return cfg, nil, err
					}
					old = step
					break
				}
			}
		}
	}
	return cfg, known, nil
}

// _uac_wserv_rd_change@5dc1d0 clears ALL bindings on the changed radio and
// AUTO bindings on subsequent radios. Auto-bind then scans every radio; child
// roles instead copy their direct CAP. This has no RUN/master/service-ON gate.
func (m *Manager) frequencyWLANsLocked(cfg *Config, old, ap cweng.APStatus, radio uint8, known map[string]cweng.APStatus) error {
	oldCaps, err := wlanCopyCapacities(old)
	if err != nil {
		return err
	}
	caps, err := wlanCopyCapacities(ap)
	if err != nil {
		return err
	}
	rows := m.wlanRowsForCopyLocked(*cfg, old, oldCaps)
	for id, slots := range rows {
		if id < radio {
			continue
		}
		for i, slot := range slots {
			s, _ := serviceByID(*cfg, slot.Service)
			if id == radio || s.AutoBindFrequencies != nil {
				slots[i] = wlanCopySlot{}
			}
		}
	}
	// The changed band's APDB profile may have a different SSID limit.
	rows[radio] = make([]wlanCopySlot, caps[radio])
	role := roamingRole(ap)
	if nativeWLANChildRole(role) {
		setAPWLANRows(cfg, ap.ID, rows)
		if parent, ok := known[ap.MeshParent]; ok {
			// Native ignores a missing CAP/copy failure after the removals.
			_ = m.copyAPWLANBindingsLocked(cfg, parent, ap)
		}
		return nil
	}
	for _, s := range cfg.Services {
		if s.AutoBindFrequencies == nil || s.Deleting {
			continue
		}
		plain := s
		plain.APBindings = nil
		if !serviceTargets(plain, ap.ID, *cfg) {
			continue
		}
		for id := range nativeAutoBindingRadios(ap, *s.AutoBindFrequencies) {
			autoBindWLANSlots(rows[id], s.ID, serviceOptions(s).VLAN)
		}
	}
	setAPWLANRows(cfg, ap.ID, rows)
	if role >= 1 && role <= 3 {
		for _, id := range slices.Sorted(maps.Keys(known)) {
			child := known[id]
			if frequencyWLANDescendant(child, ap.ID, known) {
				_ = m.copyAPWLANBindingsLocked(cfg, ap, child)
			}
		}
	}
	return nil
}

func frequencyWLANDescendant(ap cweng.APStatus, root string, known map[string]cweng.APStatus) bool {
	seen := map[string]bool{}
	for !ap.MeshOrphan && ap.MeshParent != "" && !seen[ap.ID] {
		if ap.MeshParent == root {
			return true
		}
		seen[ap.ID] = true
		var ok bool
		ap, ok = known[ap.MeshParent]
		if !ok {
			return false
		}
	}
	return false
}
