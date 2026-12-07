package admin

import (
	"context"
	"fmt"
	"net/http"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

const (
	meshRecoveryDelay      = 60 * time.Second
	meshDiscoveryDuration  = 120 * time.Second
	meshPairGrace          = 30 * time.Second
	meshDiscoveryRetention = 300 * time.Second
)

type meshDiscoveryLink struct {
	CAP      string `json:"cap_ap_id"`
	Selected bool   `json:"selected"`
	cweng.MeshDiscovery
}

type meshDiscoveryCandidate struct {
	MAC     string              `json:"mac"`
	Product uint8               `json:"product_type"`
	Allowed bool                `json:"allowed"`
	State   uint8               `json:"state"` // native0 idle,1 pairing,2 joined,3 failed,4 expired,5 forbidden
	Links   []meshDiscoveryLink `json:"links"`
}

type meshDiscoveryState struct {
	State      uint8                              `json:"state"` // native0 idle,1 scanning,2 results retained
	Recovery   bool                               `json:"recovery"`
	WaitUntil  time.Time                          `json:"wait_until"`
	Deadline   time.Time                          `json:"deadline"`
	PairUntil  time.Time                          `json:"pair_until"`
	ClearAt    time.Time                          `json:"clear_at"`
	Error      string                             `json:"error,omitempty"`
	Candidates map[string]*meshDiscoveryCandidate `json:"candidates"`
	order      []string
	targets    map[string]bool // nil is the native all-CAP scan
}

func (m *Manager) meshDiscoveryActive(ap string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.meshDiscovery.State == 1 && (m.meshDiscovery.targets == nil || m.meshDiscovery.targets[ap])
}

func meshLinkBetter(a, b cweng.MeshDiscovery) bool {
	if a.UplinkType == 1 && b.UplinkType == 2 {
		return true
	}
	if a.UplinkType == 2 && b.UplinkType == 1 {
		return false
	}
	return a.RSSI > b.RSSI
}

func (m *Manager) observeMeshDiscovery(ap cweng.APStatus, discoveries []cweng.MeshDiscovery, operations []cweng.MeshOperationStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := &m.meshDiscovery
	role := roamingRole(ap)
	current, known := m.known[ap.ID]
	if d.State != 1 || d.targets != nil && !d.targets[ap.ID] || m.config.Mesh == nil || !m.config.Mesh.Enabled || role < 1 || role > 3 || !known || !current.ConnectedAt.Equal(ap.ConnectedAt) {
		return
	}
	status := map[string]cweng.MeshOperationStatus{}
	for _, row := range operations {
		status[eventMAC(row.MAC)] = row
	}
reports:
	for _, report := range discoveries {
		// 4c2520 requires the reported parent identity to exist. The
		// candidate itself may be new, but recovery only pairs known MACs.
		if _, known := m.known[report.Parent]; !known {
			continue
		}
		row, have := status[report.MAC]
		product, allowed := uint8(1), true
		if have {
			product = row.Product
			allowed = product == 1 || (product == 0 || product == 3) && row.Policy&1 != 0
		}
		candidate := d.Candidates[report.MAC]
		if candidate == nil {
			if len(d.Candidates) >= 512 {
				continue
			}
			candidate = &meshDiscoveryCandidate{MAC: report.MAC}
			d.Candidates[report.MAC] = candidate
			d.order = append(d.order, report.MAC)
		}
		link := meshDiscoveryLink{CAP: ap.ID, MeshDiscovery: report}
		oldIndex, before := -1, -1
		for i, old := range candidate.Links {
			if oldIndex < 0 && old.CAP == ap.ID {
				if !meshLinkBetter(report, old.MeshDiscovery) {
					continue reports
				}
				oldIndex = i
				link.Selected = old.Selected
			} else if old.CAP != ap.ID && meshLinkBetter(report, old.MeshDiscovery) {
				before = i
			}
			// Native4b9528 remembers the last weaker link encountered
			// before finding both a same-CAP row and an insertion point.
			// It is not a globally sorted list or a strongest-CAP choice.
			if oldIndex >= 0 && before >= 0 {
				break
			}
		}
		if oldIndex >= 0 {
			candidate.Links = append(candidate.Links[:oldIndex], candidate.Links[oldIndex+1:]...)
			if before > oldIndex {
				before--
			}
		} else if report.UplinkType == 1 {
			for i := range candidate.Links {
				candidate.Links[i].Selected = false
			}
		}
		if before < 0 {
			before = len(candidate.Links)
		}
		candidate.Links = append(candidate.Links, meshDiscoveryLink{})
		copy(candidate.Links[before+1:], candidate.Links[before:])
		candidate.Links[before] = link
		candidate.Product, candidate.Allowed = product, allowed
		if !allowed {
			candidate.State = 5
		}
	}
}

func (m *Manager) startMeshRecoveryLocked(now time.Time) {
	m.meshDiscovery.Recovery = true
	m.meshDiscovery.WaitUntil = now.Add(meshRecoveryDelay)
}

// m.mu held through state publication and FIFO submissions. Replacing this
// state cancels all old deadlines, with no detached timer callback to race.
func (m *Manager) startMeshDiscoveryLocked(ctx context.Context, now time.Time, targets map[string]bool, send bool) error {
	recovery := m.meshDiscovery.Recovery
	m.meshDiscovery = meshDiscoveryState{Recovery: recovery, Candidates: map[string]*meshDiscoveryCandidate{}, targets: targets}
	count := 0
	for _, ap := range m.known {
		role := roamingRole(ap)
		if role < 1 || role > 3 || !meshPolicyEnabled(m.config.Mesh, ap, m.config) || targets != nil && !targets[ap.ID] {
			continue
		}
		// The native with-check callback counts enabled CAP DB rows
		// before address filtering, including a temporarily offline CAP.
		count++
		if send && ap.ConfigurationActive() && ap.HasCapability(44) {
			if _, err := m.engine.QueueAP(ctx, ap, 7, []capwap.Element{meshSetting(capwap.VendorRecord{Type: 0, Value: []byte{1}})}); err != nil {
				m.event("mesh.discovery_queue_failed", "ap_id", ap.ID, "error", err.Error())
			}
		}
	}
	if count == 0 {
		m.meshDiscovery.Error = "没有已启用的易展主节点"
		return fmt.Errorf("%s", m.meshDiscovery.Error)
	}
	m.meshDiscovery.State, m.meshDiscovery.Deadline = 1, now.Add(meshDiscoveryDuration)
	return nil
}

func (m *Manager) stopMeshDiscoveryLocked(ctx context.Context, send bool) {
	active := m.meshDiscovery.State != 0
	m.meshDiscovery = meshDiscoveryState{}
	if send && active {
		for _, ap := range m.known {
			role := roamingRole(ap)
			if ap.ConfigurationActive() && role >= 1 && role <= 3 && ap.HasCapability(44) {
				if _, err := m.engine.QueueAP(ctx, ap, 7, []capwap.Element{meshSetting(capwap.VendorRecord{Type: 0, Value: []byte{0}})}); err != nil {
					m.event("mesh.discovery_queue_failed", "ap_id", ap.ID, "error", err.Error())
				}
			}
		}
	}
}

func (m *Manager) tickMeshDiscovery(ctx context.Context, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := &m.meshDiscovery
	if d.Recovery && !d.WaitUntil.IsZero() && !now.Before(d.WaitUntil) {
		_ = m.startMeshDiscoveryLocked(ctx, now, nil, true)
	}
	if d.State == 1 && !now.Before(d.Deadline) {
		d.State = 2
		d.PairUntil, d.ClearAt = now.Add(meshPairGrace), now.Add(meshDiscoveryRetention)
		d.Recovery = false
		for _, row := range d.Candidates {
			if row.State == 0 {
				row.State = 4
			}
		}
	}
	if d.State == 2 {
		if !d.PairUntil.IsZero() && !now.Before(d.PairUntil) {
			for _, row := range d.Candidates {
				if row.State == 1 {
					row.State = 3
				}
			}
			d.PairUntil = time.Time{}
		}
		if !now.Before(d.ClearAt) {
			m.meshDiscovery = meshDiscoveryState{}
		}
		return
	}
	if !d.Recovery || d.State != 1 {
		return
	}
	// _mesh_auto_pair_task wakes each second and selects up to128 idle
	// known identities, only if their previous CAP appears in the links.
	n := 0
	for _, mac := range d.order {
		row := d.Candidates[mac]
		if row == nil || row.State != 0 || !row.Allowed {
			continue
		}
		child, known := m.known[mac]
		parent, rootKnown := m.known[child.MeshParent]
		if !known || !rootKnown || child.MeshParent == "" || !m.meshAuthorizeLocked(parent.ID, parent.ConnectedAt, mac, 1) {
			continue
		}
		for _, link := range row.Links {
			if link.CAP != parent.ID {
				continue
			}
			if n == 128 {
				return
			}
			n++
			if err := m.queueMeshPairLocked(ctx, parent, []string{mac}); err != nil {
				m.event("mesh.recovery_pair_queue_failed", "ap_id", parent.ID, "client", mac, "error", err.Error())
				return
			}
			row.State = 1
			break
		}
	}
}

func (m *Manager) dropMeshDiscoveryCAPLocked(cap string) {
	for mac, row := range m.meshDiscovery.Candidates {
		links := row.Links[:0]
		for _, link := range row.Links {
			if link.CAP != cap {
				links = append(links, link)
			}
		}
		row.Links = links
		if len(links) == 0 {
			delete(m.meshDiscovery.Candidates, mac)
		}
	}
	order := m.meshDiscovery.order[:0]
	for _, mac := range m.meshDiscovery.order {
		if m.meshDiscovery.Candidates[mac] != nil {
			order = append(order, mac)
		}
	}
	m.meshDiscovery.order = order
}

func (m *Manager) meshDiscoveryRoutes(mux *http.ServeMux) {
	m.meshPairingRoutes(mux)
	mux.HandleFunc("POST /api/mesh/discovery", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Action string `json:"action"`
		}
		if err := decodeManagement(w, r, &in); err != nil || in.Action != "start" && in.Action != "stop" {
			jsonReply(w, 400, map[string]string{"error": "action 需为 start 或 stop"})
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if in.Action == "stop" {
			m.stopMeshDiscoveryLocked(r.Context(), true)
		} else if !m.meshDiscovery.Recovery {
			if err := m.startMeshDiscoveryLocked(r.Context(), time.Now(), nil, true); err != nil {
				jsonReply(w, 409, map[string]string{"error": err.Error()})
				return
			}
		}
		jsonReply(w, 202, m.meshDiscovery)
	})
}
