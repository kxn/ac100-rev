package admin

import (
	"context"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// These native master callbacks finish at serv_packet_send acceptance. A
// later AP ACK observes the request; it cannot restart the business callback
// or prevent the next callback from submitting its own request.
type runtimeControlSubmission struct {
	AP        cweng.APStatus
	Version   string
	Submitted bool
}

func runtimeControlRecipient(ap cweng.APStatus) bool {
	role := roamingRole(ap)
	return role <= 8 && uint32(0x15f0000)&(1<<(uint32(role)+16)) != 0
}

// Only reporting/roaming controls with source-proven asynchronous senders
// use this boundary. Other producers retain their independently audited paths.
func (m *Manager) submitRuntimeControl(ctx context.Context, ap cweng.APStatus, kind string, value any, elements []capwap.Element) bool {
	if ctx.Err() != nil {
		return false
	}
	m.mu.Lock()
	ctx, generation, current := m.masterPolicyContextLocked(ctx, ap)
	if !current {
		m.mu.Unlock()
		return false
	}
	if live, ok := m.known[ap.ID]; ok && !runtimeControlRecipient(live) {
		m.mu.Unlock()
		return true // Native address selection consults the current AP DB.
	}
	key := ap.ID + "/" + kind
	version := configurationKey(value, ap.ConnectedAt)
	if m.applied[key] == version {
		flight := m.runtimeControls[key]
		accepted := flight == nil || flight.Submitted
		m.mu.Unlock()
		return accepted
	}
	if m.runtimeControls == nil {
		m.runtimeControls = map[string]*runtimeControlSubmission{}
	}
	flight := &runtimeControlSubmission{AP: ap, Version: version}
	m.runtimeControls[key] = flight
	m.applied[key] = version // A native callback attempt is consumed, including queue failure.
	if kind != "reporting" {
		m.dirtyMasterPolicyLocked(ap, generation, kind, version)
	}
	ticket, err := m.engine.QueueAP(m.itemContext(context.WithoutCancel(ctx), kind), ap, 7, elements)
	state := ApplyStatus{AP: ap.ID, Service: kind, State: "applying", At: time.Now()}
	if err != nil {
		state.State, state.Error = "blocked", err.Error()
	} else {
		flight.Submitted = true
	}
	m.status[key] = state
	m.mu.Unlock()
	if err != nil {
		return false
	}
	ticket.OnComplete(func(_ cweng.CommandResult, err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		// Identity, not a reusable content signature, owns this receipt.
		// A new master clears it; unrelated DB edits keep an accepted send.
		if m.runtimeControls[key] != flight || m.applied[key] != version {
			return
		}
		if current, ok := m.known[ap.ID]; ok && (!current.ConnectedAt.Equal(ap.ConnectedAt) || !current.ConfigurationActive()) {
			return
		}
		state.State, state.Error, state.At = "acknowledged", "", time.Now()
		if err != nil {
			state.State, state.Error = "failed", err.Error()
			if cweng.IsCommandRejection(err) {
				state.State = "rejected"
			}
		}
		m.status[key] = state
		m.wakeConfiguration()
	})
	return true
}
