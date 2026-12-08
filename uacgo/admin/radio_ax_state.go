package admin

import (
	"context"
	"slices"
	"time"
	"uacgo/cweng"
)

var nativeAXNames = [...]string{"downlink_mumimo", "uplink_mumimo", "downlink_ofdma", "uplink_ofdma", "twt", "twt", "enable_6g", "enable_6g"}

// Native bytes are authoritative when present. Public bools remain a view:
// raw255 is unset and raw2 (if reported) is not an enabled switch.
func nativeRadioAXBytes(a RadioAdvanced) [8]byte {
	if a.NativeAXState != nil {
		return *a.NativeAXState
	}
	return [8]byte{boolean(a.DownlinkMUMIMO), boolean(a.UplinkMUMIMO), boolean(a.DownlinkOFDMA), boolean(a.UplinkOFDMA), boolean(a.TWT), byte(a.GI), boolean(a.Enable6G), boolean(a.PSC6G)}
}

func withNativeRadioAXBytes(a RadioAdvanced, raw [8]byte) RadioAdvanced {
	a.NativeAXState = &raw
	a.DownlinkMUMIMO, a.UplinkMUMIMO = raw[0] == 1, raw[1] == 1
	a.DownlinkOFDMA, a.UplinkOFDMA = raw[2] == 1, raw[3] == 1
	a.TWT, a.GI, a.Enable6G, a.PSC6G = raw[4] == 1, int(int8(raw[5])), raw[6] == 1, raw[7] == 1
	return a
}

// The native SQL writer stores signedGI numerically, FF as "null", zero as
// "off", and every other switch byte as "on". Restart/restore then runs the
// SQLite row parser. Preserve live raw2 until that boundary, where it becomes1.
func restoredNativeRadioAX(raw [8]byte) [8]byte {
	for i, value := range raw {
		if i != 5 && value != 0 && value != 255 {
			raw[i] = 1
		}
	}
	return raw
}

func restoreNativeAXState(cfg *Config) {
	radios := func(rows []RadioSetting) []RadioSetting {
		rows = slices.Clone(rows)
		for i, r := range rows {
			if r.Advanced != nil && r.Advanced.NativeAXState != nil {
				r = cloneRadio(r)
				a := withNativeRadioAXBytes(*r.Advanced, restoredNativeRadioAX(nativeRadioAXBytes(*r.Advanced)))
				r.Advanced = &a
				rows[i] = r
			}
		}
		return rows
	}
	cfg.Radios = radios(cfg.Radios)
	cfg.APDefaults.Radios = radios(cfg.APDefaults.Radios)
	cfg.APProfiles = slices.Clone(cfg.APProfiles)
	for i := range cfg.APProfiles {
		cfg.APProfiles[i].Options.Radios = radios(cfg.APProfiles[i].Options.Radios)
	}
	cfg.Templates = slices.Clone(cfg.Templates)
	for i := range cfg.Templates {
		cfg.Templates[i].Options.Radios = radios(cfg.Templates[i].Options.Radios)
	}
	cfg.Groups = slices.Clone(cfg.Groups)
	for i := range cfg.Groups {
		cfg.Groups[i].Options.Radios = radios(cfg.Groups[i].Options.Radios)
	}
}

// rdmngr_db_init_11ax_feature@620c9c and check_11ax_feature@620a4c.
// notify follows the native update2 request, including FF->FF report writes;
// persistence below only publishes an actual byte change.
func transitionNativeRadioAX(a RadioAdvanced, mask byte, report *cweng.RadioFeatureDefaults, master bool) (RadioAdvanced, bool) {
	raw := nativeRadioAXBytes(a)
	notify := false
	if report != nil {
		values := [8]byte{report.DownlinkMUMIMO, report.UplinkMUMIMO, report.DownlinkOFDMA, report.UplinkOFDMA, report.TWT, byte(report.GI), report.Enable6G, report.PSC6G}
		for i, bit := range [...]byte{1, 2, 4, 8, 16, 16, 32, 32} {
			if mask&bit != 0 && raw[i] == 255 {
				raw[i], notify = values[i], true
			}
		}
	}
	if master {
		for i, value := range [...]byte{1, 1, 0, 0, 0} {
			if mask&(1<<i) != 0 && raw[i] == 255 {
				raw[i], notify = value, true
			}
		}
	}
	return withNativeRadioAXBytes(a, raw), notify
}

func nativeAXModelMask(ap cweng.APStatus) byte {
	for _, c := range ap.Capabilities {
		if c.RadioID != 1 {
			continue
		}
		features := c.Features
		if features == nil { // Synthetic/older embedded metadata may only have the view.
			features = c.ControlFeatures
		}
		var mask byte
		for i, name := range nativeAXNames[:5] {
			if features[name] {
				mask |= 1 << i
			}
		}
		if features["enable_6g"] {
			mask |= 32
		}
		return mask
	}
	return 0
}

// Join consumes only this connection's b2, not cached per-radio defaults.
// Master uses the model bitmap independently of general70, as native does.
func prepareRadioAXState(cfg *Config, ap cweng.APStatus, master bool) bool {
	if !master && (!ap.HasCapability(70) || ap.RadioFeatureDefaults == nil) {
		return false
	}
	mask := nativeAXModelMask(ap)
	if mask == 0 {
		return false
	}
	changed := false
	stored := inheritedRadioSettings(*cfg, ap.ID)
	for _, c := range ap.Capabilities {
		if c.RadioID == 0 {
			continue
		}
		r := RadioSetting{AP: ap.ID, Radio: c.RadioID}
		if i := slices.IndexFunc(stored, func(r RadioSetting) bool { return r.Radio == c.RadioID }); i >= 0 {
			r = stored[i]
		}
		initialized := r.Advanced == nil
		if initialized {
			if !completeRadioCapability(c) {
				continue
			}
			base := defaultAPRadio(ap, c)
			a := withNativeRadioAXBytes(*base.Advanced, [8]byte{255, 255, 255, 255, 255, 255, 255, 255})
			base.Advanced = &a
			r = mergeRadio(base, r)
		}
		var report *cweng.RadioFeatureDefaults
		if !master {
			report = ap.RadioFeatureDefaults
		}
		a, _ := transitionNativeRadioAX(*r.Advanced, mask, report, master)
		if !initialized && nativeRadioAXBytes(a) == nativeRadioAXBytes(*r.Advanced) {
			continue
		}
		if !changed {
			cfg.Radios = slices.Clone(cfg.Radios)
		}
		r.Advanced = &a
		putLinkedRadio(cfg, r) // Freeze this AP's row, never the shared template.
		changed = true
	}
	return changed
}

func wireNativeRadioAX(a RadioAdvanced, c cweng.RadioCapability) RadioAdvanced {
	if a.NativeAXState == nil {
		return a
	}
	a = withNativeRadioAXBytes(a, nativeRadioAXBytes(a))
	fields := []*bool{&a.DownlinkMUMIMO, &a.UplinkMUMIMO, &a.DownlinkOFDMA, &a.UplinkOFDMA, &a.TWT, nil, &a.Enable6G, &a.PSC6G}
	for i, dst := range fields {
		if dst != nil && !radioControlFeatures(c)[nativeAXNames[i]] {
			*dst = false
		}
	}
	if !radioControlFeatures(c)["twt"] {
		a.GI = -1
	}
	return a
}

// A failed durable master update is retried before any later RF producer can
// commit the unresolved bytes. It never replays the Join-report phase.
func (m *Manager) ensureRadioAXState(ctx context.Context, ap cweng.APStatus) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	generation, ok := ctx.Value(masterPolicyGenerationKey{}).(uint64)
	if !ok || !m.masterPolicyCurrentLocked(ap, generation) {
		return false
	}
	next := m.config
	if !prepareRadioAXState(&next, ap, true) {
		return true
	}
	key := ap.ID + "/radio-defaults"
	if err := m.saveAPEventConfig(next); err != nil {
		m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio-defaults", State: "failed", Error: err.Error(), At: time.Now()}
		return false
	}
	delete(m.status, key)
	m.wakeConfiguration()
	return false // The caller's snapshot predates this durable DB update.
}
