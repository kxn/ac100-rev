package admin

import (
	"context"
	"errors"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type meshRuntimeControls struct {
	Enabled   bool
	Automatic bool // global setting, independent of a temporary AP window
	Mode      uint8
	Edit      uint64
	LocalEdit uint64
}

type meshRuntimePlan struct {
	ap         cweng.APStatus
	cfg        Config
	generation uint64
	master     meshMasterSnapshot
	desired    meshRuntimeControls
	version    string
	elements   []capwap.Element
	tickets    []*cweng.CommandTicket
	err        error
}

func meshRuntimeVersion(ap cweng.APStatus, cfg Config, master meshMasterSnapshot) string {
	return configurationKey(struct {
		Members   []string
		Policy    *MeshConfig
		Options   APOptions
		Sub       uint32
		Automatic bool
		Role      uint8
		Parent    string
		Recovery  bool
	}{master.Members, cfg.Mesh, func() APOptions { o, _ := effectiveAPOptions(cfg, ap); return o }(), ap.SubCapabilities[44], cfg.Mesh != nil && cfg.Mesh.AutoAdd, roamingRole(ap), ap.MeshParent, master.Recovery}, ap.ConnectedAt)
}

func (m *Manager) beginMeshRuntimeLocked(ctx context.Context, p *meshRuntimePlan) bool {
	if ctx.Err() != nil || !m.masterPolicyCurrentLocked(p.ap, p.generation) || p.desired.Edit != m.meshEditSequence || p.desired.LocalEdit != m.meshLocalEdits[p.ap.ID] || p.cfg.dispatchSnapshot && p.cfg.dispatchGeneration != m.configurationGeneration {
		return false
	}
	key := p.ap.ID + "/mesh-network"
	current := m.meshMasterSnapshots[p.ap.ID]
	alreadyApplied := m.applied[key] == p.version
	if alreadyApplied && current.Controls != nil && current.Controls.Edit == p.desired.Edit && current.Controls.LocalEdit == p.desired.LocalEdit {
		return false
	}
	if err := m.touchPolicyLocked(p.ap.ID, "mesh-network"); err != nil {
		p.err = err
		m.status[key] = ApplyStatus{AP: p.ap.ID, Service: "mesh-network", State: "failed", Error: err.Error(), At: time.Now()}
		return false
	}
	if !alreadyApplied && len(p.elements) > 0 {
		m.dirtyMasterPolicyLocked(p.ap, p.generation, "mesh-network", p.version)
	}
	return true
}

func (m *Manager) queueMeshRuntimeElementLocked(ctx context.Context, p *meshRuntimePlan, el capwap.Element) *cweng.CommandTicket {
	ticket, err := m.engine.QueueAP(m.itemContext(ctx, "mesh-network"), p.ap, 7, []capwap.Element{el})
	p.err = errors.Join(p.err, err)
	if ticket != nil {
		p.tickets = append(p.tickets, ticket)
	}
	return ticket
}

func (m *Manager) publishMeshRuntimeLocked(p *meshRuntimePlan) {
	p.master.Controls = &p.desired
	m.meshMasterSnapshots[p.ap.ID] = p.master
	m.noteMeshCredentialsLocked(p.ap, p.cfg.Mesh)
	m.applied[p.ap.ID+"/mesh-network"] = p.version
	m.status[p.ap.ID+"/mesh-network"] = ApplyStatus{AP: p.ap.ID, Service: "mesh-network", State: "queued", At: time.Now()}
}

// ACK identity follows the actual master and this immutable edit. An unrelated
// configuration generation or the resync tail cannot discard its result.
func (m *Manager) waitMeshRuntime(ctx context.Context, p *meshRuntimePlan) {
	err := p.err
	for _, ticket := range p.tickets {
		_, ackErr := ticket.Wait(ctx)
		err = errors.Join(err, ackErr)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.meshMasterSnapshots[p.ap.ID]
	ap, known := m.known[p.ap.ID]
	if known && (!ap.ConnectedAt.Equal(p.ap.ConnectedAt) || !ap.ConfigurationActive() || roamingRole(ap) != p.master.Role || ap.MeshParent != p.master.Parent) || current.Generation != p.master.Generation || m.applied[p.ap.ID+"/mesh-network"] != p.version || current.Controls == nil || current.Controls.Edit != p.desired.Edit || current.Controls.LocalEdit != p.desired.LocalEdit {
		m.event("mesh.runtime_result_ignored", "ap_id", p.ap.ID, "sequence", p.desired.Edit, "local_sequence", p.desired.LocalEdit, "failed", err != nil)
		return
	}
	st := ApplyStatus{AP: p.ap.ID, Service: "mesh-network", State: "acknowledged", At: time.Now()}
	if err != nil {
		st.State, st.Error = "failed", err.Error()
	}
	m.status[p.ap.ID+"/mesh-network"] = st
	m.event("mesh.runtime_result", "ap_id", p.ap.ID, "sequence", p.desired.Edit, "local_sequence", p.desired.LocalEdit, "state", st.State)
}

// Each original sender returns after submission, before its ACK. The master
// stops at a synchronous sender error; independent setter fields continue.
func (m *Manager) submitMeshRuntimeLocked(ctx context.Context, p *meshRuntimePlan) bool {
	if !m.beginMeshRuntimeLocked(ctx, p) {
		return false
	}
	var storageErr error
	for _, el := range p.elements {
		m.queueMeshRuntimeElementLocked(ctx, p, el)
		if p.err != nil && p.master.Controls == nil {
			break
		}
		if p.master.Controls == nil {
			rows, _ := capwap.ParseVendorList(el.Value[10:])
			if len(rows) == 1 && rows[0].Type == 11 {
				storageErr = errors.Join(storageErr, m.persistMeshMasterSwitchLocked(p))
			}
		}
	}
	if p.master.Controls == nil && p.err == nil {
		p.err = errors.Join(p.err, m.queueMeshWANLocked(ctx, p.ap, false))
	}
	p.err = errors.Join(p.err, storageErr)
	m.publishMeshRuntimeLocked(p)
	return true
}

func (m *Manager) applyMeshRuntime(ctx context.Context, p *meshRuntimePlan) {
	m.mu.Lock()
	submitted := m.submitMeshRuntimeLocked(ctx, p)
	m.mu.Unlock()
	if submitted {
		m.waitMeshRuntime(ctx, p)
	}
}

// OnMaster runs with the reporting session locked. This submits the native
// priority125 callback immediately; no session readers or ACK waits are used.
func (m *Manager) queueMeshMasterLocked(ap cweng.APStatus) {
	p := m.planMeshRuntimeLocked(ap, m.config, m.masterPolicyGenerations[ap.ID])
	if p == nil {
		_ = m.queueMeshWANLocked(context.Background(), ap, false)
		return
	}
	p.master.AwaitingResync = true
	if m.submitMeshRuntimeLocked(context.Background(), p) {
		go m.waitMeshRuntime(context.Background(), p)
	}
}
