package cweng

import "slices"

// WithRadioBand selects an APDB private51/sub15 profile without modifying the
// advertised tree. Keep the model's original band so clearing an override can
// restore it even when the input is an already projected controller snapshot.
// A band is supported only when the AP/model actually supplied that profile.
func (a APStatus) WithRadioBand(radio uint8, band string) (APStatus, bool) {
	for i, base := range a.Capabilities {
		if base.RadioID != radio {
			continue
		}
		var profiles []RadioCapability
		seen := map[*RadioCapability]bool{}
		for p := &base; p != nil && !seen[p] && len(profiles) < 4; p = p.Alternate {
			seen[p] = true
			profiles = append(profiles, *p)
		}
		at := slices.IndexFunc(profiles, func(c RadioCapability) bool { return c.Band == band })
		if at < 0 {
			return a, false
		}
		origin := base.DefaultBand
		if origin == "" {
			origin = base.Band
		}
		selected := profiles[at]
		selected.RadioID, selected.DefaultBand = radio, origin
		selected.Source = base.Source
		// These controls are AP-wide (radio1 bitmap/general70 and privateb2),
		// not the alternate profile's unfinalized per-radio feature bitmap.
		selected.ControlFeatures, selected.AXDefaults = base.ControlFeatures, base.AXDefaults
		selected = effectiveRadioPower(selected, a.HasCapability(38))
		selected.Alternate = nil
		tail := &selected.Alternate
		for j, c := range profiles {
			if j == at {
				continue
			}
			c.RadioID, c.DefaultBand, c.Alternate = radio, origin, nil
			*tail = &c
			tail = &c.Alternate
		}
		a.Capabilities = slices.Clone(a.Capabilities)
		a.Capabilities[i] = selected
		return a, true
	}
	return a, false
}
