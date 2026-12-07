package admin

import (
	"context"
	"sort"
	"uacgo/capwap"
	"uacgo/cweng"
)

// mesh_db_init restores CAP rows before other roles. Its restore visitor
// forces roles2/3 on and enables the stored CAP of an existing RE. This is
// a startup database pass, not mesh_cb_for_ap_join or a reconnect action.
// New has not published this Manager yet; saved APs have no live transport.
func (m *Manager) initializeStoredMeshSwitches() bool {
	var changed bool
	m.config, changed = prepareStoredMeshSwitches(m.config, m.known)
	return changed
}

func prepareStoredMeshSwitches(cfg Config, known map[string]cweng.APStatus) (Config, bool) {
	if cfg.Mesh == nil || !cfg.Mesh.Enabled {
		return cfg, false
	}
	targets := map[string]bool{}
	for id, ap := range known {
		switch roamingRole(ap) {
		case 2, 3:
			targets[id] = true
		case 4, 5, 6, 8:
			if _, exists := known[ap.MeshParent]; exists {
				targets[ap.MeshParent] = true
			}
		}
	}
	ids := make([]string, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	cfg.APProfiles = append([]APProfile{}, cfg.APProfiles...)
	changed := false
	for _, id := range ids {
		idx := -1
		for i := range cfg.APProfiles {
			if cfg.APProfiles[i].AP == id {
				idx = i
				break
			}
		}
		if idx >= 0 && cfg.APProfiles[idx].Options.Mesh != nil && *cfg.APProfiles[idx].Options.Mesh {
			continue
		}
		if idx < 0 {
			cfg.APProfiles = append(cfg.APProfiles, APProfile{AP: id})
			idx = len(cfg.APProfiles) - 1
		}
		on := true
		cfg.APProfiles[idx].Options.Mesh = &on
		changed = true
	}
	return cfg, changed
}

// This is the DB byte update within mesh_wtp_packet_send, after successful
// RE-list submission. It is not a new management operation or master event.
// Persist only this byte under m.mu; do not cancel unrelated in-flight AP
// callbacks by treating the native DB write as a fresh global configuration.
func (m *Manager) persistMeshMasterSwitchLocked(p *meshRuntimePlan) error {
	if p.cfg.Mesh == nil || !p.cfg.Mesh.Enabled || p.master.Role != 2 && p.master.Role != 3 {
		return nil
	}
	if err := m.checkConfigurationRestore(); err != nil {
		return err
	}
	next := m.config
	next.APProfiles = append([]APProfile{}, next.APProfiles...)
	idx := -1
	for i := range next.APProfiles {
		if next.APProfiles[i].AP == p.ap.ID {
			idx = i
			break
		}
	}
	if idx >= 0 && next.APProfiles[idx].Options.Mesh != nil && *next.APProfiles[idx].Options.Mesh {
		return nil
	}
	if idx < 0 {
		next.APProfiles = append(next.APProfiles, APProfile{AP: p.ap.ID})
		idx = len(next.APProfiles) - 1
	}
	on := true
	next.APProfiles[idx].Options.Mesh = &on
	next.Version++
	if err := atomicJSON(m.path, next); err != nil {
		m.event("mesh.master_local_switch", "ap_id", p.ap.ID, "error", err.Error())
		return err
	}
	m.config = next
	m.configurationGeneration++ // reject pre-update snapshots, not master epochs
	p.cfg = next
	p.version = meshRuntimeVersion(p.ap, next, p.master)
	// The native DB routine only stores+notifies SQLite; it does not
	// generate another configuration commit for this forced local byte.
	m.event("mesh.master_local_switch", "ap_id", p.ap.ID, "enabled", true)
	return nil
}

func meshLocalSwitch(cfg Config, ap cweng.APStatus) bool {
	o, err := effectiveAPOptions(cfg, ap)
	return err == nil && o.Mesh != nil && *o.Mesh
}

// apmngr_set_ap_mesh_switch compares the stored byte, updates the DB and
// submits21 before returning. A pending ACK must not merge multiple edits.
// The global and role normalization has already run in the HTTP editor.
func (m *Manager) dispatchMeshLocalEditLocked(ctx context.Context, id string, before Config) (failures []map[string]string) {
	ap, ok := m.known[id]
	if !ok || !ap.HasCapability(44) || m.config.Mesh == nil || !m.config.Mesh.Enabled || meshLocalSwitch(before, ap) == meshLocalSwitch(m.config, ap) {
		return nil
	}
	defer func() {
		if !meshLocalSwitch(m.config, ap) {
			failures = append(failures, m.closeMeshCAPLocked(ctx, id)...)
		}
	}()
	if m.meshLocalEdits == nil {
		m.meshLocalEdits = map[string]uint64{}
	}
	m.meshLocalEdits[id]++
	if !ap.ConfigurationActive() {
		return nil
	}
	p := m.planMeshRuntimeLocked(ap, m.config, m.masterPolicyGenerations[id])
	if p == nil {
		return nil
	}
	p.elements = nil
	if role := roamingRole(ap); role >= 1 && role <= 3 {
		p.elements = []capwap.Element{meshSetting(capwap.VendorRecord{Type: 21, Value: []byte{0, boolean(p.desired.Enabled)}})}
	}
	ctx = context.WithoutCancel(ctx)
	if !m.beginMeshRuntimeLocked(ctx, p) {
		if p.err != nil {
			return []map[string]string{{"ap_id": id, "error": p.err.Error()}}
		}
		return nil
	}
	for _, el := range p.elements {
		m.queueMeshRuntimeElementLocked(ctx, p, el)
	}
	m.publishMeshRuntimeLocked(p)
	go m.waitMeshRuntime(context.Background(), p)
	m.event("mesh.local_switch_submitted", "ap_id", id, "local_sequence", p.desired.LocalEdit, "enabled", p.desired.Enabled, "accepted", p.err == nil)
	if p.err != nil {
		return []map[string]string{{"ap_id": id, "error": p.err.Error()}}
	}
	return nil
}
