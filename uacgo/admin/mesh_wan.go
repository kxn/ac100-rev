package admin

import (
	"context"
	"net/http"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// V4 mesh_wan_status_send_interval@4bdac4 sends immediately at init, then
// rearms for 600 seconds. mesh_global_config_init@4ba47c initializes code2.
// This is runtime state supplied by the upstream connectivity notifier,
// not an inferred Internet test or part of the persisted Mesh credentials.
const meshWANRefreshInterval = 600 * time.Second

type meshWANDispatch struct {
	Connection time.Time
	Master     uint64
	Sequence   uint64
	Status     uint8
}

// m.mu held through queue submission: a periodic read must not enqueue an
// older status behind a concurrent WAN notification or replacement master.
func (m *Manager) meshWANMasterLocked(ap cweng.APStatus) uint64 {
	if snapshot, ok := m.meshMasterSnapshots[ap.ID]; ok && snapshot.Connection.Equal(ap.ConnectedAt) && snapshot.Role == roamingRole(ap) && snapshot.Parent == ap.MeshParent {
		return snapshot.Generation
	}
	return m.masterPolicyGenerations[ap.ID]
}

func (m *Manager) queueMeshWANLocked(ctx context.Context, ap cweng.APStatus, force bool) error {
	role := roamingRole(ap)
	if ctx.Err() != nil || !ap.ConfigurationActive() || role < 1 || role > 3 || !ap.SupportsMeshWANStatus() {
		return nil
	}
	if m.meshWANDispatched == nil {
		m.meshWANDispatched = map[string]meshWANDispatch{}
	}
	previous, have := m.meshWANDispatched[ap.ID]
	master := m.meshWANMasterLocked(ap)
	if !force && have && previous.Connection.Equal(ap.ConnectedAt) && previous.Master == master && previous.Status == m.meshWANStatus {
		return nil
	}
	ctx = m.commandContext(ctx, ap, m.config.Version, "mesh-wan-status")
	ticket, err := m.engine.QueueAP(ctx, ap, 7, []capwap.Element{meshSetting(capwap.VendorRecord{Type: 0x18, Value: []byte{m.meshWANStatus}})})
	if err != nil {
		m.event("mesh.wan_queue_failed", "ap_id", ap.ID, "error", err.Error())
		return err
	}
	m.meshWANSequence++
	dispatch := meshWANDispatch{Connection: ap.ConnectedAt, Master: master, Sequence: m.meshWANSequence, Status: m.meshWANStatus}
	m.meshWANDispatched[ap.ID] = dispatch
	key := ap.ID + "/mesh-wan-status"
	m.status[key] = ApplyStatus{AP: ap.ID, Service: "mesh-wan-status", State: "queued", At: time.Now()}
	go func() {
		_, err := ticket.Wait(context.Background())
		m.mu.Lock()
		defer m.mu.Unlock()
		current, known := m.known[ap.ID]
		if !known {
			current = ap
		}
		if m.meshWANDispatched[ap.ID] != dispatch || known && (!current.ConnectedAt.Equal(ap.ConnectedAt) || !current.ConfigurationActive()) || m.meshWANMasterLocked(current) != dispatch.Master {
			return
		}
		st := ApplyStatus{AP: ap.ID, Service: "mesh-wan-status", State: "acknowledged", At: time.Now()}
		if err != nil {
			st.State, st.Error = "failed", err.Error()
		}
		m.status[key] = st
	}()
	return nil
}

func (m *Manager) applyMeshWAN(ctx context.Context, ap cweng.APStatus, generation uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.masterPolicyCurrentLocked(ap, generation) {
		m.queueMeshWANLocked(ctx, ap, false)
	}
}

func (m *Manager) refreshMeshWAN(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ap := range m.known {
		m.queueMeshWANLocked(ctx, ap, true)
	}
}

// The firmware's ac_mesh_wan_status JCS callback updates runtime state and
// sends it to all eligible CAPs immediately. Keep the standalone equivalent
// explicit; do not guess a value from the AC host's default route.
func (m *Manager) meshWANRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/mesh/wan-status", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Status *uint8 `json:"wan_status"`
		}
		if err := decodeManagement(w, r, &in); err != nil || in.Status == nil || *in.Status > 3 {
			jsonReply(w, 400, map[string]string{"error": "wan_status 需为 0–3 的状态码"})
			return
		}
		m.mu.Lock()
		m.meshWANStatus = *in.Status
		for _, ap := range m.known {
			m.queueMeshWANLocked(r.Context(), ap, true)
		}
		m.mu.Unlock()
		jsonReply(w, 202, map[string]uint8{"wan_status": *in.Status})
	})
}
