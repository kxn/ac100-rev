package admin

import (
	"fmt"
	"slices"
	"uacgo/cweng"
	"unicode/utf8"
)

// First registration copies a model template once, just as apmngr_ap_add
// does. Reconnects, old inventory rows, and imported AP snapshots never
// become new devices merely because they lack a live session.
func (m *Manager) registerAPJoin(ap cweng.APStatus, first bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ap = m.observedRadioFrequencyLocked(ap)
	if ap.VapParent != "" {
		ap.MeshPAP, ap.MeshPAPKnown = ap.VapParent, true
	}
	if _, known := m.known[ap.ID]; known {
		first = false
	}
	next := m.config
	next.meshInventory = m.known
	next.APProfiles = append([]APProfile{}, next.APProfiles...)
	exists := false
	for _, p := range next.APProfiles {
		exists = exists || p.AP == ap.ID
	}
	changed := false
	created := false
	template := ""
	if !exists && !slices.Contains(next.RetiredAPs, ap.ID) {
		p, matched, err := m.initialAPProfileLocked(next, ap, first)
		if err != nil {
			return err
		}
		template = matched
		next.APProfiles = append(next.APProfiles, p)
		changed = true
		created = true
	}
	// Original Join applies IP strategies after creating/finding the entry.
	// Encapsulated children inherit their parent group and skip that IP pass.
	changed = m.groupAPJoined(&next, ap) || changed
	// Creation's RF inherit listener copies the template's stored frequency
	// before its WLAN listener reads the new entry. It is not a JCS edit.
	var err error
	ap, err = radioFrequencyAP(next, ap)
	if err != nil {
		return err
	}
	if first && created {
		changed = m.initializeNativeRadiosLocked(&next, ap) || changed
		if err := m.initializeTemplateWLANsLocked(&next, ap, template); err != nil {
			return err
		}
		if err := m.initializeChildWLANsLocked(&next, ap); err != nil {
			return err
		}
	}
	changed = m.resetModelJoinRadiosLocked(&next, m.known[ap.ID], ap) || changed
	changed = m.initializeAdditionalNativeRadiosLocked(&next, m.known[ap.ID], ap) || changed
	ap, err = radioFrequencyAP(next, ap)
	if err != nil {
		return err
	}
	changed = prepareRadioAXState(&next, ap, false) || changed
	m.initializeRadioOperationsForJoinLocked(next, ap)
	changed = m.refreshModelJoinWLANsLocked(&next, m.known[ap.ID], ap) || changed
	changed = resumeMeshRFJoin(&next, ap) || changed
	changed = m.prepareMeshRFFactsLocked(&next, ap) || changed
	m.noteWLANCAPChangeLocked(m.known[ap.ID], ap)
	changed = m.prepareWLANFactsLocked(&next, ap) || changed
	if changed {
		if err := m.saveAPJoinConfig(next, ap); err != nil {
			return err
		}
		m.wlanCAPEvents = nil
		m.meshRFFreeze = nil
		m.config.meshRFHold = nil
	}
	m.event("ap.registration", "ap_id", ap.ID, "session", ap.ConnectedAt,
		"first", first && !exists, "model_id", ap.ModelID, "initial_template", template,
		"group", apGroup(next, ap.ID), "encapsulated", ap.Encapsulated)
	role := roamingRole(ap)
	if row := m.meshDiscovery.Candidates[ap.ID]; row != nil && row.State == 1 && (role >= 1 && role <= 6 || role == 8) {
		row.State = 2
	}
	return nil
}

// The AP creation path preserves its freshly computed Mesh switch instead of
// copying that byte from the model template (V6 apmngr_ap_add, +0x234).
func initialTemplateOptions(o APOptions, ap cweng.APStatus, cfg Config) APOptions {
	o = inheritedRadioOptions(supportedInheritedOptions(cloneOptions(o), ap), ap)
	// rdmngr_api_for_apmngr_inherit skips disabled parent radios entirely.
	// A template's AP parameter block does not itself contain RF rows.
	o.Radios = slices.DeleteFunc(o.Radios, func(r RadioSetting) bool { return r.Enabled != nil && !*r.Enabled })
	// +0x1cc is FIT/FAT button state; creation preserves its capability default.
	o.FitFatButton = nil
	if ap.HasCapability(73) {
		off := false
		o.FitFatButton = &off
	}
	// Region is +0x3c1, outside the copied parameter block.
	o.RegionCode = nil
	// RFMode is the post-Join role selector (+0x3c0), outside the copy.
	o.RFMode = nil
	if ap.HasCapability(44) {
		enabled := cfg.Mesh != nil && cfg.Mesh.Enabled && (roamingRole(ap) == 2 || roamingRole(ap) == 3)
		o.Mesh = &enabled
	} else {
		o.Mesh = nil
	}
	return o
}

// m.mu held. Plan copied model defaults without dispatching a creation
// listener; HDAP must commit both identities before those listeners run.
func (m *Manager) initialAPProfileLocked(next Config, ap cweng.APStatus, first bool) (APProfile, string, error) {
	template, namePrefix := "", ap.Model
	p := APProfile{AP: ap.ID}
	if ap.MeshParent != "" {
		p.Group = apGroup(next, ap.MeshParent)
	}
	if first {
		p.Options = initialTemplateOptions(APOptions{}, ap, next)
		for _, t := range next.Templates {
			if !t.ApplyOnJoin || ap.ModelID == 0 || t.ModelID != ap.ModelID {
				continue
			}
			if ap.HDAPModel && roamingRole(ap) > 3 {
				continue // HDAP coordinator does not even look up a RE template.
			}
			namePrefix = t.Name
			if roamingRole(ap) > 3 {
				break // Ordinary RE may borrow the name, but not parameters/group/RF.
			}
			template = t.ID
			p.InitialTemplate, p.Group = t.ID, t.Group
			p.Options = initialTemplateOptions(t.Options, ap, next)
			break
		}
	}
	if first && ap.Name == "" && namePrefix != "" {
		// Original apmngr_ap_add keeps a provided WTP name; otherwise it
		// appends the assigned ID to template/model name, up to154 bytes.
		suffix := fmt.Sprintf("-%04d", ap.EntryID)
		maxPrefix := 153 - len(suffix)
		if maxPrefix > 148 {
			maxPrefix = 148
		}
		for len(namePrefix) > maxPrefix {
			_, size := utf8.DecodeLastRuneInString(namePrefix)
			namePrefix = namePrefix[:len(namePrefix)-size]
		}
		p.Name = namePrefix + suffix
	}
	if first && ap.HDAPModel && ap.HDAPPeerID != nil && namePrefix != "" {
		// The HDAP coordinator uses one base name/first allocated ID
		// for both MACs, even when the upper-MAC half Joins first.
		for len(namePrefix) > 145 {
			_, size := utf8.DecodeLastRuneInString(namePrefix)
			namePrefix = namePrefix[:len(namePrefix)-size]
		}
		p.Name = fmt.Sprintf("%s-%04d_%02d", namePrefix, ap.HDAPBaseID, ap.HDAPDirection)
		if len(p.Name) > 153 {
			p.Name = p.Name[:153]
		}
	}
	if first && ap.HDAPModel && ap.HDAPPeerID != nil && ap.HDAPDirection == 2 {
		// apmngr_db_hdap_add sets the upper-MAC record's legacy
		// ap_trunk (+0x124) and LED (+0x1b8) to the unset sentinel.
		p.Options.Trunk, p.Options.LED = nil, nil
		unsetLED := uint32(0xffffffff)
		p.Options.NativeLEDValue = &unsetLED
	}
	// _apmngr_pkt_re_config_follow_cap inherits the parent's region only
	// when both parent and child advertise that control (capability65).
	if first && ap.MeshParent != "" && ap.HasCapability(65) {
		if parent, ok := m.known[ap.MeshParent]; ok && parent.HasCapability(65) {
			parentOptions, err := effectiveAPOptions(next, parent)
			if err != nil {
				return APProfile{}, "", err
			}
			p.Options.RegionCode = parentOptions.RegionCode
		}
	}
	return p, template, nil
}

// The native RF connect listener materializes missing records before later
// Join feature callbacks and checksum_update(...,0). Reconnects must retain
// existing DB rows instead of running the fresh zero/reset path again.
func (m *Manager) initializeNativeRadiosLocked(cfg *Config, ap cweng.APStatus) bool {
	return m.initializeNativeRadioSetLocked(cfg, ap, nil)
}

func (m *Manager) initializeNativeRadioSetLocked(cfg *Config, ap cweng.APStatus, selected map[uint8]bool) bool {
	parent := m.known[ap.MeshParent]
	enabled := map[uint8]bool{}
	role := roamingRole(ap)
	if role == 4 || role == 5 || role == 6 || role == 8 {
		for _, r := range effectiveRadioConfigBase(*cfg, parent).Radios {
			if r.AP == parent.ID && r.Enabled != nil {
				enabled[r.Radio] = *r.Enabled
			}
		}
	}
	enables := modelRadioEnables(ap.Capabilities, parent.Capabilities, enabled)
	stored := inheritedRadioSettings(*cfg, ap.ID)
	changed := false
	for _, c := range ap.Capabilities {
		if selected != nil && !selected[c.RadioID] {
			continue
		}
		if !completeRadioCapability(c) {
			continue
		}
		if slices.ContainsFunc(cfg.Radios, func(r RadioSetting) bool { return r.AP == ap.ID && r.Radio == c.RadioID }) {
			continue
		}
		r := newNativeRadio(ap, c, enables[c.RadioID])
		for _, over := range stored {
			if over.Radio == c.RadioID {
				r = mergeRadio(r, over)
				if over.Channel != nil {
					copyNativeRFChannel(&r, over)
				}
				break
			}
		}
		if !changed {
			cfg.Radios = slices.Clone(cfg.Radios)
		}
		putLinkedRadio(cfg, r)
		changed = true
	}
	return changed
}

// Model-reset stops at a missing RD; the later connect listener allocates
// that missing row and continues. Do not mistake old implicit Go defaults
// or source-less imported profiles for proof of a fresh native record.
func (m *Manager) initializeAdditionalNativeRadiosLocked(cfg *Config, old, ap cweng.APStatus) bool {
	if old.ID == "" || len(old.Capabilities) == 0 {
		return false
	}
	existing := map[uint8]bool{}
	for _, c := range old.Capabilities {
		existing[c.RadioID] = true
	}
	for i := 1; i <= old.Radios && i <= 8; i++ {
		existing[uint8(i)] = true
	}
	selected := map[uint8]bool{}
	stored := inheritedRadioSettings(*cfg, ap.ID)
	for _, c := range ap.Capabilities {
		if existing[c.RadioID] {
			continue
		}
		if slices.ContainsFunc(stored, func(r RadioSetting) bool { return r.Radio == c.RadioID }) {
			continue
		}
		selected[c.RadioID] = true
	}
	return m.initializeNativeRadioSetLocked(cfg, ap, selected)
}

// resolveVapParent is the Admin-side half of Join private 0x8c: look up the
// station's current AP and confirm it still has an authenticated inventory
// entry, matching wsta_db_get_entry_by_mac + apmngr_db_entry_get_by_id.
func (m *Manager) resolveVapParent(mac [6]byte) string {
	if m.clients == nil {
		return ""
	}
	parent, ok := m.clients.APIDForMAC(mac)
	if !ok || parent == "" {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.identities[parent]; !ok {
		return ""
	}
	return parent
}
