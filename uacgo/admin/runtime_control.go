package admin

import (
	"context"
	"encoding/binary"
	"encoding/hex"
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
	Trace         []map[string]any
}

// controlWireTrace records the private CAPWAP element type, declared payload
// length and complete payload hex for the 0x55/0x66/0x9d/0x57 wire controls.
// It is diagnostic data only and does not participate in delivery decisions.
func controlWireTrace(elements []capwap.Element) []map[string]any {
	out := make([]map[string]any, 0, len(elements))
	for _, el := range elements {
		if el.Type != 0x25 || len(el.Value) < 10 {
			continue
		}
		typ := binary.BigEndian.Uint16(el.Value[6:8])
		n := int(binary.BigEndian.Uint16(el.Value[8:10]))
		if 10+n > len(el.Value) {
			continue
		}
		value := el.Value[10 : 10+n]
		out = append(out, map[string]any{
			"type": typ, "length": len(value), "hex": hex.EncodeToString(value),
			"envelope_hex": hex.EncodeToString(el.Value),
		})
	}
	return out
}

func (m *Manager) logControlSubmit(ap cweng.APStatus, kind string, trace []map[string]any) {
	if len(trace) == 0 {
		return
	}
	m.event("control.wire_submit", "ap_id", ap.ID, "session", ap.ConnectedAt, "kind", kind, "controls", trace)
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
	flight := &runtimeControlSubmission{AP: ap, Version: version, NativeGlobal: nativeGlobal, Trace: controlWireTrace(elements)}
	m.runtimeControls[key] = flight
	m.applied[key] = version
	if kind != "reporting" && kind != "usb" {
		m.dirtyMasterPolicyLocked(ap, generation, kind, version)
	}
	m.logControlSubmit(ap, kind, flight.Trace)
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
		m.event("control.wire_result", "ap_id", ap.ID, "session", ap.ConnectedAt, "kind", kind,
			"state", "blocked", "error", err.Error(), "queue_error", err.Error(),
			"receipt_error", "", "callback_error", "", "controls", flight.Trace)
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
		m.event("control.wire_result", "ap_id", ap.ID, "session", ap.ConnectedAt, "kind", kind,
			"state", state.State, "error", state.Error,
			"queue_error", eventError(flight.QueueError), "receipt_error", eventError(flight.ReceiptError),
			"callback_error", eventError(flight.CallbackError), "controls", flight.Trace)
		m.wakeConfiguration()
	})
}
