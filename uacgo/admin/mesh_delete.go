package admin

import (
	"context"
	"sort"
	"uacgo/capwap"
	"uacgo/cweng"
)

func (m *Manager) meshDeletionTargetsLocked(parent string, roles ...uint8) []cweng.APStatus {
	var targets []cweng.APStatus
	for _, ap := range m.known {
		match := false
		for _, role := range roles {
			match = match || roamingRole(ap) == role
		}
		if !match {
			continue
		}
		if parent != "" && m.meshCAPForAPLocked(ap).ID != parent {
			continue
		}
		targets = append(targets, ap)
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].EntryID != targets[j].EntryID {
			return targets[i].EntryID < targets[j].EntryID
		}
		return targets[i].ID < targets[j].ID
	})
	return targets
}

func (m *Manager) meshCAPForAPLocked(ap cweng.APStatus) cweng.APStatus {
	seen := map[string]bool{}
	for ap.MeshParent != "" && !seen[ap.ID] {
		seen[ap.ID] = true
		var ok bool
		ap, ok = m.known[ap.MeshParent]
		if !ok {
			return cweng.APStatus{}
		}
	}
	return ap
}

func (m *Manager) queueMeshDeleteUnpairLocked(ctx context.Context, cap cweng.APStatus, mac string) error {
	if !cap.ConfigurationActive() || !cap.HasCapability(44) {
		return nil
	}
	rows, err := meshActionRecords("unpair", []string{mac})
	if err != nil {
		return err
	}
	_, err = m.engine.QueueAP(context.WithoutCancel(ctx), cap, 7, []capwap.Element{meshSetting(rows...)})
	return err
}

// Both inventoryMu and mu held. AP-manager DB deletion/Leave precedes the
// Mesh Delete callback, and every Delete callback precedes final Reset sends.
// Keep the removed connection pinned until its Reset completes; never retire
// the MAC as a permanent membership denial.
func (m *Manager) deleteMeshAPsLocked(ctx context.Context, targets []cweng.APStatus, reason string) []map[string]string {
	ctx = context.WithoutCancel(ctx)
	var failures []map[string]string
	type resetTarget struct {
		ap, cap  cweng.APStatus
		retained bool
	}
	var resets []resetTarget
	addReset := func(ap, cap cweng.APStatus, retained bool) {
		if ap.Online || roamingRole(ap) == 5 && cap.ConfigurationActive() {
			resets = append(resets, resetTarget{ap, cap, retained})
		}
	}
	fail := func(id string, err error) {
		if err != nil {
			failures = append(failures, map[string]string{"ap_id": id, "error": err.Error()})
		}
	}
	for _, ap := range targets {
		if _, ok := m.known[ap.ID]; !ok {
			continue
		}
		cap := m.meshCAPForAPLocked(ap)
		if reason == "global_mesh_close_router" && !m.engine.ForgetAPDatabase(ap) {
			continue
		}
		err := m.forgetMeshAPLocked(ap)
		fail(ap.ID, err)
		if _, stillKnown := m.known[ap.ID]; stillKnown {
			if err != nil {
				// Native address collection precedes DB deletion. A DB
				// failure skips Leave/Delete, but still sends that Reset.
				addReset(ap, cap, true)
			}
			continue
		}
		if m.config.Mesh != nil && m.config.Mesh.Enabled {
			fail(ap.ID, m.queueMeshDeleteUnpairLocked(ctx, cap, ap.ID))
		}
		m.engine.ForgetAPDatabase(ap)
		m.event("mesh.ap_delete_callback", "ap_id", ap.ID, "reason", reason)
		addReset(ap, cap, false)
	}
	for _, target := range resets {
		ap := target.ap
		var elements []capwap.Element
		if role := roamingRole(ap); role == 2 || role == 3 {
			elements = []capwap.Element{privateSetting(0x23, []byte{0, 0, 0, 3})}
		}
		var ticket *cweng.CommandTicket
		var err error
		if roamingRole(ap) == 5 && (!target.retained || !ap.Online) {
			ticket, err = m.engine.QueueDeletedMeshReset(ctx, target.cap, ap.ID, ap.ConnectedAt)
		} else {
			ticket, err = m.engine.QueueAP(ctx, ap, 17, elements)
		}
		fail(ap.ID, err)
		m.event("mesh.ap_delete_reset_submitted", "ap_id", ap.ID, "reason", reason, "accepted", ticket != nil)
	}
	return failures
}

func (m *Manager) closeMeshCAPLocked(ctx context.Context, id string) []map[string]string {
	cap, ok := m.known[id]
	role := roamingRole(cap)
	if !ok || role < 1 || role > 3 {
		return nil
	}
	if m.meshDiscovery.State != 0 {
		m.dropMeshDiscoveryCAPLocked(id)
	}
	targets := m.meshDeletionTargetsLocked(id, 4, 5, 6, 8)
	if len(targets) > 50 {
		targets = targets[:50]
	}
	var failures []map[string]string
	for _, child := range targets {
		if current, exists := m.known[child.ID]; !exists || !current.ConnectedAt.Equal(child.ConnectedAt) {
			continue
		}
		var peer cweng.APStatus
		if child.HDAPPeerID != nil {
			for _, candidate := range m.known {
				if candidate.EntryID == *child.HDAPPeerID {
					peer = candidate
					break
				}
			}
		}
		// Preserve the original preliminary CAP-MAC operation. The actual
		// child MAC is sent by the subsequent Mesh Delete callback above.
		if m.config.Mesh != nil && m.config.Mesh.Enabled {
			if err := m.queueMeshDeleteUnpairLocked(ctx, cap, cap.ID); err != nil {
				failures = append(failures, map[string]string{"ap_id": cap.ID, "error": err.Error()})
			}
		}
		failures = append(failures, m.deleteMeshAPsLocked(ctx, []cweng.APStatus{child}, "local_mesh_close")...)
		// close_ap_mesh_switch_cb reads +0x298 from the captured child
		// entry, then performs a separate peer deletion (and Reset).
		if peer.ID != "" {
			failures = append(failures, m.deleteMeshAPsLocked(ctx, []cweng.APStatus{peer}, "local_mesh_close_peer")...)
		}
	}
	return failures
}
