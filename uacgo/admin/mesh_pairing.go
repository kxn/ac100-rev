package admin

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// m.mu held. Native4c14ac filters to active CAP addresses with main44.
// A valid selector with no matching address succeeds without a packet;
// pairing callers still advance the candidate state in that case.
func (m *Manager) queueMeshPairLocked(ctx context.Context, ap cweng.APStatus, macs []string) error {
	role := roamingRole(ap)
	if !ap.ConfigurationActive() || role < 1 || role > 3 || !ap.HasCapability(44) {
		return nil
	}
	records, err := meshActionRecords("pair", macs)
	if err != nil {
		return err
	}
	_, err = m.engine.QueueAP(ctx, ap, 7, []capwap.Element{meshSetting(records...)})
	return err
}

func (m *Manager) selectMeshDiscoveryCAPLocked(mac, cap string) error {
	row := m.meshDiscovery.Candidates[mac]
	if m.meshDiscovery.State != 1 || row == nil || row.State != 0 {
		return fmt.Errorf("仅能在扫描期间选择待配对节点的上联")
	}
	// 4b9418 stops at the first wired link, even before reaching the
	// requested CAP. It sets one flag and does not clear older flags.
	for i, link := range row.Links {
		if link.UplinkType == 1 {
			break
		}
		if link.CAP == cap {
			row.Links[i].Selected = true
			return nil
		}
	}
	return fmt.Errorf("此上联不在可选择的无线链路中")
}

// pairMeshDiscoveriesLocked implements4bc18c/4bbfb8. Group and candidate
// order follow the discovery DB; selected flags take precedence over its
// first link. The first overflowing50-node CAP group ends collection,
// rather than silently batching or continuing into later candidates.
func (m *Manager) pairMeshDiscoveriesLocked(ctx context.Context) ([]MeshJob, error) {
	if m.meshDiscovery.State != 1 || m.config.Mesh == nil || !m.config.Mesh.Enabled {
		return nil, fmt.Errorf("请先启动全网扫描")
	}
	groups, order := map[string][]string{}, []string{}
	for _, mac := range m.meshDiscovery.order {
		row := m.meshDiscovery.Candidates[mac]
		if row == nil || row.State != 0 || len(row.Links) == 0 {
			continue
		}
		cap := row.Links[0].CAP
		for _, link := range row.Links {
			if link.Selected {
				cap = link.CAP
				break
			}
		}
		// Preserve explicit standalone membership denials/retired IDs.
		if m.meshExplicitlyDeniedLocked(cap, mac) {
			continue
		}
		if len(groups[cap]) == 50 {
			break
		}
		if len(groups[cap]) == 0 {
			order = append(order, cap)
		}
		groups[cap] = append(groups[cap], mac)
	}
	jobs := []MeshJob{}
	for _, cap := range order {
		ap, known := m.known[cap]
		if !known {
			return jobs, fmt.Errorf("主 AP 已不在设备库中")
		}
		m.pruneMeshJobsLocked()
		if len(m.meshJobs) >= 1000 {
			return jobs, fmt.Errorf("Mesh 操作记录已满")
		}
		now := time.Now()
		job := MeshJob{ID: fmt.Sprintf("mesh-%d", now.UnixNano()), AP: cap, Action: "pair", MACs: groups[cap], State: "waiting_report", Started: now, Updated: now, Connection: ap.ConnectedAt}
		m.meshJobs[job.ID] = job
		// Publish durable explicit admission before submitting the packet,
		// so an immediate child Join sees its authorization under this lock.
		if err := atomicJSON(m.meshJobsPath(), m.meshJobs); err != nil {
			delete(m.meshJobs, job.ID)
			return jobs, err
		}
		if err := m.queueMeshPairLocked(ctx, ap, job.MACs); err != nil {
			job.State, job.Error = "uncertain", err.Error()
			m.meshJobs[job.ID] = job
		} else {
			for _, mac := range job.MACs {
				m.meshDiscovery.Candidates[mac].State = 1
			}
		}
		jobs = append(jobs, job)
	}
	return jobs, atomicJSON(m.meshJobsPath(), m.meshJobs)
}

func (m *Manager) meshExplicitlyDeniedLocked(cap, mac string) bool {
	for _, retired := range m.config.RetiredAPs {
		if retired == cap || retired == mac {
			return true
		}
	}
	var latest *MeshJob
	for _, job := range m.meshJobs {
		legacyCompleted := m.config.Mesh.Members == nil && job.State == "completed"
		pending := (job.State == "sending" || job.State == "waiting_report") && time.Since(job.Started) < 5*time.Minute
		if job.AP != cap || !meshMembershipAction(job.Action) || !legacyCompleted && !pending {
			continue
		}
		for _, candidate := range job.MACs {
			if candidate == mac && (latest == nil || job.Started.After(latest.Started)) {
				copy := job
				latest = &copy
			}
		}
	}
	if latest != nil {
		return latest.Action == "unpair" || latest.Action == "delete"
	}
	for _, member := range m.config.Mesh.Members {
		if member.Parent == cap && member.MAC == mac {
			return !member.Allowed
		}
	}
	return false
}

func (m *Manager) meshPairingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/mesh/discovery/select", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			MAC string `json:"mac"`
			CAP string `json:"cap_ap_id"`
		}
		if err := decodeManagement(w, r, &in); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		for _, id := range []string{in.MAC, in.CAP} {
			mac, err := net.ParseMAC(id)
			if err != nil || len(mac) != 6 || mac.String() != id {
				jsonReply(w, 400, map[string]string{"error": "需规范的节点与主 AP MAC"})
				return
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.selectMeshDiscoveryCAPLocked(in.MAC, in.CAP); err != nil {
			jsonReply(w, 409, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 202, m.meshDiscovery.Candidates[in.MAC])
	})
	mux.HandleFunc("POST /api/mesh/discovery/pair", func(w http.ResponseWriter, r *http.Request) {
		var in struct{}
		if err := decodeManagement(w, r, &in); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		jobs, err := m.pairMeshDiscoveriesLocked(r.Context())
		if err != nil {
			jsonReply(w, 409, map[string]any{"error": err.Error(), "jobs": jobs})
			return
		}
		jsonReply(w, 202, map[string]any{"jobs": jobs})
	})
}
