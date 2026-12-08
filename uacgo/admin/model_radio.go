package admin

import (
	"reflect"
	"slices"
	"sort"
	"uacgo/cweng"
)

func modelRadioEnables(target, parent []cweng.RadioCapability, enabled map[uint8]bool) map[uint8]bool {
	target, parent = slices.Clone(target), slices.Clone(parent)
	sort.Slice(target, func(i, j int) bool { return target[i].RadioID < target[j].RadioID })
	sort.Slice(parent, func(i, j int) bool { return parent[i].RadioID < parent[j].RadioID })
	byBand := map[string][]uint8{}
	for _, c := range parent {
		if (c.Band == "2.4 GHz" || c.Band == "5 GHz") && len(byBand[c.Band]) < 4 {
			byBand[c.Band] = append(byBand[c.Band], c.RadioID)
		}
	}
	two, five := 0, 0
	out := map[uint8]bool{}
	for _, c := range target {
		ordinal := 0
		if c.Band == "2.4 GHz" {
			two++
			ordinal = two
		} else {
			// Native counts all nonzero frequency codes in the high-band
			// ordinal, even though only frequency1 can inherit an enable bit.
			five++
			ordinal = five
		}
		out[c.RadioID] = true
		if choices := byBand[c.Band]; len(choices) > 0 {
			if value, ok := enabled[choices[min(ordinal, len(choices))-1]]; ok {
				out[c.RadioID] = value
			}
		}
	}
	return out
}

// init_comPara resets the common block independently of RRST draft defaults.
// It selects auto channel and the model's default width after the HDAP rule.
func modelResetRadio(ap cweng.APStatus, c cweng.RadioCapability, enabled bool, previous RadioSetting) RadioSetting {
	ap.RadioLinkage = nil
	r := defaultAPRadio(ap, c)
	if band := radioBandCode(c.Band); band >= 0 {
		r.Frequency = &band
	}
	r.Enabled = &enabled
	a := r.Advanced
	// init_comPara writes all eight AX bytes toFF. Join and master
	// callbacks resolve them later; model reset must not consult cached b2.
	*a = withNativeRadioAXBytes(*a, [8]byte{255, 255, 255, 255, 255, 255, 255, 255})
	a.Mode, a.Bandwidth = 7, 2
	if c.Band == "2.4 GHz" {
		a.Mode = 6
	}
	if c.Band == "5 GHz" {
		if c.SupportAC {
			a.Mode = 9
		}
	}
	if c.SupportAX && (c.Band == "2.4 GHz" || c.Band == "5 GHz") {
		a.Mode = 10
		if c.Band == "5 GHz" {
			a.Mode = 11
		}
	}
	if c.SupportBE && (c.Band == "2.4 GHz" || c.Band == "5 GHz") {
		a.Mode = 12
		if c.Band == "5 GHz" {
			a.Mode = 13
		}
	}
	if ap.HDAPModel && c.Band == "2.4 GHz" {
		a.Bandwidth = 0
	}
	if c.DefaultBandwidth != nil && *c.DefaultBandwidth >= 0 {
		a.Bandwidth = *c.DefaultBandwidth
	}
	// EDCA is a separate DB block; model common-parameter initialization
	// must not erase a previously stored queue profile.
	if ap.HasCapability(61) && previous.Advanced != nil && previous.Advanced.EDCA != nil {
		a.EDCA = cloneRadio(previous).Advanced.EDCA
		if ap.SubCapabilities[61]&2 == 0 {
			a.EDCA.Mode = nil
		}
	}
	modelResetRFState(previous, &r)
	return r
}

// Event12 runs while the old role/CAP is still installed. Only the common
// radio block is reset; newer per-AP policy and the WLAN callback are separate.
func (m *Manager) resetModelJoinRadiosLocked(cfg *Config, old, ap cweng.APStatus) bool {
	if !wlanModelJoinEvent(old, ap) {
		return false
	}
	view := ap
	if old.HardwareVersion != ap.HardwareVersion || old.FirmwareID != ap.FirmwareID {
		var ok bool
		view, ok = m.engine.ModelRadioView(ap, old.HardwareVersion, old.FirmwareID)
		if !ok {
			m.event("ap.radio_model_reset_unavailable", "ap_id", ap.ID, "reason", "model_lookup")
			return false
		}
	}
	// apdb_get_dft_radio_freq_by_id selects the model default, even when
	// the former entry/template had selected an alternate physical band.
	if initial, err := radioFrequencyAP(Config{}, view); err == nil {
		view = initial
	}
	parent, known := m.known[old.MeshParent]
	values := map[uint8]bool{}
	if known {
		for _, r := range effectiveRadioConfig(*cfg, parent).Radios {
			if r.AP == parent.ID && r.Enabled != nil {
				values[r.Radio] = *r.Enabled
			}
		}
	}
	enables := modelRadioEnables(view.Capabilities, parent.Capabilities, values)
	existing := map[uint8]bool{}
	for _, c := range old.Capabilities {
		existing[c.RadioID] = true
	}
	for i := 1; i <= old.Radios && i <= 31; i++ {
		existing[uint8(i)] = true
	}
	previous := map[uint8]RadioSetting{}
	for _, r := range effectiveRadioConfigBase(*cfg, old).Radios {
		if r.AP == ap.ID {
			previous[r.Radio] = r
		}
	}
	// Read the actual retained preferences, before wire capability filtering.
	// init_comPara preserves these four bytes even across a capability change.
	for radio, p := range previous {
		previous[radio] = retainedRSSIRadio(*cfg, old.ID, p)
	}
	for _, r := range cfg.Radios {
		if r.AP == ap.ID {
			existing[r.Radio] = true
		}
	}
	before, beforeState := cfg.Radios, cfg.MeshRadioState
	cfg.Radios = slices.Clone(cfg.Radios)
	reset := map[uint8]bool{}
	caps := map[uint8]cweng.RadioCapability{}
	for _, c := range view.Capabilities {
		caps[c.RadioID] = c
	}
	for i := 1; i <= len(view.Capabilities); i++ {
		radio := uint8(i)
		c, found := caps[radio]
		if !existing[radio] || !found || !completeRadioCapability(c) {
			// Original stops on the first missing RD record, retaining the
			// earlier resets, and the event emitter ignores its return.
			m.event("ap.radio_model_reset_unavailable", "ap_id", ap.ID, "radio", radio, "reason", "radio_lookup")
			break
		}
		putLinkedRadio(cfg, modelResetRadio(view, c, enables[radio], previous[radio]))
		reset[radio] = true
	}
	cfg.MeshRadioState = slices.DeleteFunc(slices.Clone(cfg.MeshRadioState), func(s MeshRadioState) bool { return s.AP == ap.ID && reset[s.Radio] })
	return !reflect.DeepEqual(before, cfg.Radios) || !reflect.DeepEqual(beforeState, cfg.MeshRadioState)
}
