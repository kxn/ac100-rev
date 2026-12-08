package admin

import (
	"reflect"
	"slices"
	"sort"
	"uacgo/cweng"
)

func closestCAPRadio(ap cweng.APStatus, radio uint8, parent cweng.APStatus) uint8 {
	position, ok := nativeRefreshRadioPositions(ap)[radio]
	if !ok {
		return 0
	}
	caps := slices.Clone(parent.Capabilities)
	sort.Slice(caps, func(i, j int) bool { return caps[i].RadioID < caps[j].RadioID })
	selected := uint8(0)
	positions := nativeRefreshRadioPositions(parent)
	for _, c := range caps {
		band := positions[c.RadioID][0]
		if band == position[0] {
			position[1]--
			selected = c.RadioID
		}
		// Original performs this check after every iteration, including a
		// nonmatching first frequency when the requested ordinal is zero.
		if position[1] < 1 {
			return c.RadioID
		}
	}
	return selected
}

func capRadioStates(ap, parent cweng.APStatus, enabled map[uint8]bool) map[uint8]bool {
	out := map[uint8]bool{}
	for _, c := range ap.Capabilities {
		out[c.RadioID] = true
		if source := closestCAPRadio(ap, c.RadioID, parent); source != 0 {
			if value, known := enabled[source]; known {
				out[c.RadioID] = value
			}
		}
	}
	return out
}

func meshRadioDetached(cfg Config, ap cweng.APStatus) bool {
	if ap.MeshOrphan {
		return true
	}
	for _, state := range meshRadioStates(cfg) {
		if state.Detached && state.AP == ap.ID && state.ModelID == ap.ModelID && state.Hardware == ap.HardwareVersion && (ap.MeshParent == "" || state.Parent == ap.MeshParent) {
			return true
		}
	}
	return false
}

func (m *Manager) queueMeshRFFreezeLocked(ap cweng.APStatus) {
	if _, waiting := m.meshRFFreeze[ap.ID]; waiting || hasString(m.config.RetiredAPs, ap.ID) {
		return
	}
	cfg := m.config
	cfg.meshInventory = m.known
	base := map[uint8]RadioSetting{}
	for _, r := range effectiveRadioConfigBase(cfg, ap).Radios {
		if r.AP == ap.ID {
			base[r.Radio] = r
		}
	}
	var rows []MeshRadioState
	for _, r := range effectiveRadioConfig(cfg, ap).Radios {
		if r.AP != ap.ID || r.Advanced == nil || r.Enabled == nil {
			continue
		}
		r = cloneRadio(r)
		clients := r.Advanced.MaxClients
		rows = append(rows, MeshRadioState{AP: ap.ID, Radio: r.Radio, Baseline: meshRadioBaseline(base[r.Radio]), CommonBaseline: meshCommonBaseline(base[r.Radio]),
			ModelID: ap.ModelID, Hardware: ap.HardwareVersion, Detached: true, Parent: ap.MeshParent,
			NativeChannel: retainedNativeRFChannelPointer(r),
			Enabled:       r.Enabled, MaxClients: &clients, Channel: r.Channel, Power: r.Power, PowerLevel: r.PowerLevel, Mode: r.Advanced.Mode, Bandwidth: r.Advanced.Bandwidth})
	}
	if len(rows) != 0 {
		if m.meshRFFreeze == nil {
			m.meshRFFreeze = map[string][]MeshRadioState{}
		}
		m.meshRFFreeze[ap.ID] = rows
		// A batch may already hold an older Config without the observation
		// cache. Invalidate it before publishing the CAP's new parent.
		m.invalidateMasterPolicyLocked(ap.ID)
		// Observed DB facts must remain effective even if saving the
		// configuration fails after the accepted CAP snapshot is replaced.
		m.config.meshRFHold = slices.DeleteFunc(slices.Clone(m.config.meshRFHold), func(s MeshRadioState) bool { return s.AP == ap.ID })
		m.config.meshRFHold = append(m.config.meshRFHold, rows...)
	}
}

// Capture against the accepted old inventory before replacing its CAP row.
// A CAP becoming an RE clears its old subtree; its old children cannot start
// following the moving CAP's new owner while disconnect callbacks are queued.
func (m *Manager) noteMeshRFLossLocked(old, ap cweng.APStatus) {
	if old.ID == "" || old.ConnectedAt.After(ap.ConnectedAt) && (!old.InventoryOnly || ap.InventoryOnly) {
		return
	}
	if !old.MeshOrphan && ap.MeshOrphan || old.MeshParent != "" && ap.MeshParent == "" {
		m.queueMeshRFFreezeLocked(old)
	}
	if old.MeshParent == "" && ap.MeshParent != "" && roamingRole(old) >= 1 && roamingRole(old) <= 3 {
		cfg := m.config
		cfg.meshInventory = m.known
		for id, child := range m.known {
			if id != old.ID {
				if root, ok := meshRootForRadio(cfg, child); ok && root.ID == old.ID {
					m.queueMeshRFFreezeLocked(child)
				}
			}
		}
	}
}

// The new Join is the RF connect event. Keep retained values for copyFlag0,
// while allowing the current CAP's controlled fields to be copied again.
func resumeMeshRFJoin(cfg *Config, ap cweng.APStatus) bool {
	if ap.MeshOrphan || ap.MeshParent == "" {
		return false
	}
	parent, ok := cfg.meshInventory[ap.MeshParent]
	if !ok || len(parent.Capabilities) == 0 {
		return false
	}
	changed := false
	cfg.meshRFHold = slices.DeleteFunc(slices.Clone(cfg.meshRFHold), func(s MeshRadioState) bool { return s.AP == ap.ID })
	cfg.MeshRadioState = slices.Clone(cfg.MeshRadioState)
	for i, state := range cfg.MeshRadioState {
		if state.AP == ap.ID && state.Detached {
			cfg.MeshRadioState[i].Detached = false
			changed = true
		}
	}
	return changed
}

func (m *Manager) prepareMeshRFFactsLocked(cfg *Config, fresh cweng.APStatus) bool {
	before := cfg.MeshRadioState
	skippedJoin := false
	ids := []string{}
	for id := range m.meshRFFreeze {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if hasString(cfg.RetiredAPs, id) {
			continue
		}
		if fresh.ID == id && !fresh.MeshOrphan && fresh.MeshParent != "" {
			if parent, ok := m.known[fresh.MeshParent]; ok && len(parent.Capabilities) > 0 {
				skippedJoin = true
				continue
			}
		}
		ap, known := m.known[id]
		if !known {
			continue
		}
		base := effectiveRadioConfigBase(*cfg, ap)
		for _, state := range m.meshRFFreeze[id] {
			for _, r := range base.Radios {
				if r.AP != id || r.Radio != state.Radio || state.ModelID != ap.ModelID || state.Hardware != ap.HardwareVersion {
					continue
				}
				cfg.MeshRadioState = slices.DeleteFunc(slices.Clone(cfg.MeshRadioState), func(s MeshRadioState) bool { return s.AP == id && s.Radio == state.Radio })
				cfg.MeshRadioState = append(cfg.MeshRadioState, state)
			}
		}
	}
	changed := !reflect.DeepEqual(before, cfg.MeshRadioState)
	if !changed && !skippedJoin {
		m.meshRFFreeze = nil
		m.config.meshRFHold = nil
		cfg.meshRFHold = nil
	}
	return changed || skippedJoin
}

func meshRadioStates(cfg Config) []MeshRadioState {
	if len(cfg.meshRFHold) == 0 {
		return cfg.MeshRadioState
	}
	rows := slices.Clone(cfg.MeshRadioState)
	for _, held := range cfg.meshRFHold {
		rows = slices.DeleteFunc(rows, func(s MeshRadioState) bool { return s.AP == held.AP && s.Radio == held.Radio })
		rows = append(rows, held)
	}
	return rows
}
