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
}

// Each original sender returns after submission, before its ACK. A master
// callback stops on a submission error; the global setter's independent
// field senders continue. Accepted FIFO packets survive a caller timeout.
func (m *Manager) applyMeshRuntime(ctx context.Context, ap cweng.APStatus, cfg Config, generation uint64, master meshMasterSnapshot, desired meshRuntimeControls, value any, elements []capwap.Element) {
	if ctx.Err() != nil {
		return
	}
	const kind = "mesh-network"
	ctx = m.itemContext(ctx, kind)
	key, version := ap.ID+"/"+kind, configurationKey(value, ap.ConnectedAt)
	m.mu.Lock()
	alreadyApplied := m.applied[key] == version
	done := alreadyApplied && master.Controls != nil && master.Controls.Edit == desired.Edit
	m.mu.Unlock()
	if done {
		return
	}
	err := m.touchPolicy(ap.ID, kind)
	if err != nil {
		m.mu.Lock()
		if m.masterPolicyCurrentLocked(ap, generation) {
			m.status[key] = ApplyStatus{AP: ap.ID, Service: kind, State: "failed", Error: err.Error(), At: time.Now()}
		}
		m.mu.Unlock()
		return
	}
	if !alreadyApplied && len(elements) > 0 && !m.dirtyMasterPolicy(ap, generation, kind, version) {
		return
	}
	m.mu.Lock()
	if ctx.Err() != nil || !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	var tickets []*cweng.CommandTicket
	if err == nil {
		for _, el := range elements {
			ticket, queueErr := m.engine.QueueAP(ctx, ap, 7, []capwap.Element{el})
			if queueErr != nil {
				err = errors.Join(err, queueErr)
				if master.Controls == nil {
					break
				}
				continue
			}
			tickets = append(tickets, ticket)
		}
		if master.Controls == nil && err == nil {
			err = errors.Join(err, m.queueMeshWANLocked(ctx, ap, false))
		}
		// These describe the attempted native callback, not proof that the
		// AP applied it. ACK failure must not create a second business send
		// thirty seconds later; the transport owns ACK/retry handling.
		master.Controls = &desired
		m.meshMasterSnapshots[ap.ID] = master
		m.noteMeshCredentialsLocked(ap, cfg.Mesh)
		m.applied[key] = version
	}
	m.status[key] = ApplyStatus{AP: ap.ID, Service: kind, State: "queued", At: time.Now()}
	m.mu.Unlock()
	for _, ticket := range tickets {
		_, ackErr := ticket.Wait(ctx)
		err = errors.Join(err, ackErr)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.meshMasterSnapshots[ap.ID]
	if !m.masterPolicyCurrentLocked(ap, generation) || m.applied[key] != version || current.Controls == nil || current.Controls.Edit != desired.Edit {
		return
	}
	st := ApplyStatus{AP: ap.ID, Service: kind, State: "acknowledged", At: time.Now()}
	if err != nil {
		st.State, st.Error = "failed", err.Error()
	}
	m.status[key] = st
}
