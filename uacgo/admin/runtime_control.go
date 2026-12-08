package admin

import (
	"context"
	"errors"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// These native master callbacks finish at serv_packet_send acceptance. A
// later AP ACK observes the request; it cannot restart the business callback
// or prevent the next callback from submitting its own request.
type runtimeControlSubmission struct {
	AP            cweng.APStatus
	Version       string
	Submitted     bool
	NativeGlobal  bool
	Pending       int
	QueueError    error
	ReceiptError  error
	CallbackError error // Native producer return, distinct from an ignored sub-command failure.
}

func runtimeControlRecipient(ap cweng.APStatus) bool {
	role := roamingRole(ap)
	return role <= 8 && uint32(0x15f0000)&(1<<(uint32(role)+16)) != 0
}

// Only controls with source-proven asynchronous senders
// use this boundary. Other producers retain their independently audited paths.
func (m *Manager) submitRuntimeControl(ctx context.Context, ap cweng.APStatus, kind string, value any, elements []capwap.Element) bool {
	if ctx.Err() != nil {
		return false
	}
	m.mu.Lock()
	delivery, accepted := m.queueRuntimeControlLocked(ctx, ap, kind, value, elements, false)
	m.mu.Unlock()
	m.observeRuntimeControl(delivery)
	return accepted
}

type runtimeControlDelivery struct {
	Flight *runtimeControlSubmission
	Kind   string
	Ticket *cweng.CommandTicket
}

// Manager.mu held; the caller attaches observers after unlocking, or in a
// separate goroutine when a native synchronous DB writer owns this mutex.
func (m *Manager) queueRuntimeControlLocked(ctx context.Context, ap cweng.APStatus, kind string, value any, elements []capwap.Element, nativeGlobal bool) (*runtimeControlDelivery, bool) {
	ctx, generation, current := m.masterPolicyContextLocked(ctx, ap)
	if !current {
		return nil, false
	}
	if live, ok := m.known[ap.ID]; ok && !runtimeControlRecipient(live) {
		return nil, true
	}
	key := ap.ID + "/" + kind
	version := configurationKey(value, ap.ConnectedAt)
	if !nativeGlobal && m.applied[key] == version {
		flight := m.runtimeControls[key]
		return nil, flight == nil || flight.Submitted
	}
	if m.runtimeControls == nil {
		m.runtimeControls = map[string]*runtimeControlSubmission{}
	}
	flight := &runtimeControlSubmission{AP: ap, Version: version, NativeGlobal: nativeGlobal}
	m.runtimeControls[key] = flight
	m.applied[key] = version
	if kind != "reporting" && kind != "usb" {
		m.dirtyMasterPolicyLocked(ap, generation, kind, version)
	}
	ticket, err := m.engine.QueueAP(m.itemContext(context.WithoutCancel(ctx), kind), ap, 7, elements)
	state := ApplyStatus{AP: ap.ID, Service: kind, State: "applying", At: time.Now()}
	if err != nil {
		state.State, state.Error = "blocked", err.Error()
	} else {
		flight.Submitted = true
		flight.Pending = 1
	}
	m.status[key] = state
	if err != nil {
		return nil, false
	}
	return &runtimeControlDelivery{Flight: flight, Kind: kind, Ticket: ticket}, true
}

func (m *Manager) observeRuntimeControl(delivery *runtimeControlDelivery) {
	if delivery == nil {
		return
	}
	flight, kind := delivery.Flight, delivery.Kind
	ap := flight.AP
	key := ap.ID + "/" + kind
	delivery.Ticket.OnComplete(func(_ cweng.CommandResult, err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		// Identity, not a reusable content signature, owns this receipt.
		// A new master clears it; unrelated DB edits keep an accepted send.
		if m.runtimeControls[key] != flight || m.applied[key] != flight.Version {
			return
		}
		if current, ok := m.known[ap.ID]; ok && (!current.ConnectedAt.Equal(ap.ConnectedAt) || !current.ConfigurationActive()) {
			return
		}
		flight.Pending--
		flight.ReceiptError = errors.Join(flight.ReceiptError, err)
		state := m.status[key] // Preserve producer metadata such as EffectiveEnabled.
		state.State, state.Error, state.At = "acknowledged", "", time.Now()
		if flight.Pending > 0 {
			state.State = "applying"
		}
		if flight.ReceiptError != nil {
			state.State, state.Error = "failed", flight.ReceiptError.Error()
			if cweng.IsCommandRejection(flight.ReceiptError) {
				state.State = "rejected"
			}
		}
		if flight.QueueError != nil {
			state.State, state.Error = "blocked", flight.QueueError.Error()
		}
		m.status[key] = state
		m.wakeConfiguration()
	})
}
