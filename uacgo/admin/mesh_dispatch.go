package admin

import (
	"context"
	"sort"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// The native setter is one ordered business operation: send a field to all
// eligible APs, then move to the next field. It never waits for AP ACKs and
// cannot be coalesced into the reconciliation worker's latest snapshot.
// m.mu remains held from durable configuration publication through submission.
func (m *Manager) dispatchMeshManagementLocked(ctx context.Context, before Config, recover bool) []map[string]string {
	ctx = context.WithoutCancel(ctx)
	p := m.config.Mesh
	if p == nil {
		return nil
	}
	old := before.Mesh
	oldEnabled, oldAuto := old != nil && old.Enabled, old != nil && old.AutoAdd
	switchChanged := oldEnabled != p.Enabled
	backhaulChanged := meshBackhaulVersion(old, time.Time{}) != meshBackhaulVersion(p, time.Time{})
	passwordChanged := meshPasswordVersion(old, time.Time{}) != meshPasswordVersion(p, time.Time{})
	failures := []map[string]string{}
	if switchChanged && !p.Enabled {
		failures = append(failures, m.deleteMeshAPsLocked(ctx, m.meshDeletionTargetsLocked("", 5), "global_mesh_close_router")...)
	}
	aps := []cweng.APStatus{}
	for _, ap := range m.known {
		if ap.ConfigurationActive() && ap.HasCapability(44) {
			aps = append(aps, ap)
		}
	}
	sort.Slice(aps, func(i, j int) bool {
		if aps[i].EntryID != aps[j].EntryID {
			return aps[i].EntryID < aps[j].EntryID
		}
		return aps[i].ID < aps[j].ID
	})
	plans := []*meshRuntimePlan{}
	for _, ap := range aps {
		plan := m.planMeshRuntimeLocked(ap, m.config, m.masterPolicyGenerations[ap.ID])
		if plan == nil {
			continue
		}
		plan.elements = nil // management fields, not the master callback
		role := roamingRole(ap)
		if switchChanged && role >= 1 && role <= 3 {
			plan.elements = append(plan.elements, meshSetting(capwap.VendorRecord{Type: 21, Value: []byte{0, boolean(plan.desired.Enabled)}}))
		}
		credentials := meshRuntimeCredentials(p, ap, meshBackhaulVersion(old, ap.ConnectedAt), meshPasswordVersion(old, ap.ConnectedAt))
		// meshRuntimeCredentials provides the sender role filters as well as
		// the10-before15 order. The comparison here is global DB state.
		for _, el := range credentials {
			rows, _ := capwap.ParseVendorList(el.Value[10:])
			if len(rows) == 1 && (rows[0].Type == 10 && backhaulChanged || rows[0].Type == 15 && passwordChanged) {
				plan.elements = append(plan.elements, el)
			}
		}
		if oldAuto != p.AutoAdd && (role >= 1 && role <= 4 || role == 6 || role == 8) {
			plan.elements = append(plan.elements, meshSetting(capwap.VendorRecord{Type: 14, Value: []byte{boolean(p.AutoAdd), 1}}))
		}
		// Lua do_settings always supplies bh_work_mode, even for a partial
		// or identical save, and the native sender excludes only role7.
		if role != 7 && ap.SupportsMeshBackhaulMode() {
			plan.elements = append(plan.elements, meshSetting(capwap.VendorRecord{Type: 23, Value: []byte{meshBackhaulMode(p)}}))
		}
		if m.beginMeshRuntimeLocked(ctx, plan) {
			plans = append(plans, plan)
		} else if plan.err != nil {
			failures = append(failures, map[string]string{"ap_id": ap.ID, "error": plan.err.Error()})
		}
	}
	for _, phase := range []uint16{21, 10, 15, 14, 23} {
		for _, plan := range plans {
			for _, el := range plan.elements {
				rows, _ := capwap.ParseVendorList(el.Value[10:])
				if len(rows) == 1 && rows[0].Type == phase {
					ticket := m.queueMeshRuntimeElementLocked(ctx, plan, el)
					var command uint64
					if ticket != nil {
						command = ticket.ID
					}
					m.event("mesh.management_field_submitted", "sequence", plan.desired.Edit, "ap_id", plan.ap.ID, "field", phase, "command_id", command, "accepted", ticket != nil)
				}
			}
		}
		if phase == 21 && switchChanged && recover {
			if p.Enabled {
				m.startMeshRecoveryLocked(time.Now())
			} else {
				// mesh_stop_re_auto_add_proc cancels only the recovery wait;
				// it does not discard an active discovery list or its timers.
				m.meshDiscovery.Recovery = false
				m.meshDiscovery.WaitUntil = time.Time{}
			}
		}
	}
	for _, plan := range plans {
		m.publishMeshRuntimeLocked(plan)
		if plan.err != nil {
			failures = append(failures, map[string]string{"ap_id": plan.ap.ID, "error": plan.err.Error()})
		}
		go m.waitMeshRuntime(context.Background(), plan)
	}
	if oldEnabled && !recover && (backhaulChanged || switchChanged && !p.Enabled) {
		failures = append(failures, m.deleteMeshAPsLocked(ctx, m.meshDeletionTargetsLocked("", 4, 5, 6, 8), "global_mesh_child_cleanup")...)
	}
	m.event("mesh.management_submitted", "sequence", m.meshEditSequence, "targets", len(plans), "queue_errors", len(failures))
	return failures
}
