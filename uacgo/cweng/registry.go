package cweng

import (
	"sort"
	"sync"

	"uacgo/capwap"
)

// Handler processes one control message and appends elements to the response
// packet (serv_mngr_handle @0x599368 calls each handler with
// (parsed_pkt, basic, response); responses are built by the handlers adding
// elements, exactly like the vendor listeners do).
//
// For REQUEST messages the engine passes Rsp non-nil; handlers add response
// elements. The bool result feeds the FSM CHECK_PASSED/CHECK_FAILED event
// (ac_msg_handle: ac_packet_is_right(response)).
type Handler func(ctx *Ctx, req *capwap.ParsedPacket, rsp *capwap.ParsedPacket) bool

// Ctx carries per-call environment (worker/session) to handlers.
type Ctx struct {
	Session *Session // nil for session-less discovery requests
	// Abort is set by a listener that cannot produce a valid response at
	// all (for example AP persistence failure). It is not a general
	// listener result: serv_mngr_handle ignores those and still runs the
	// whole chain.
	Abort bool
}

// registration mirrors serv_msg_mngr_register(msg_type, priority, fn): the
// per-type list is kept sorted by ascending priority (insert-walk in the
// binary) and every handler runs in order.
type registration struct {
	prio   uint16
	name   string
	handle Handler
}

type registry struct {
	mu   sync.RWMutex
	msgs map[uint32][]registration
	ents map[uint][]registration // ent events 0..3
}

func newRegistry() *registry {
	return &registry{msgs: make(map[uint32][]registration), ents: make(map[uint][]registration)}
}

// Register mirrors serv_msg_mngr_register @0x599c78 (sorted insert by priority).
func (r *registry) Register(msgType uint32, prio uint16, name string, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.msgs[msgType]
	list = append(list, registration{prio: prio, name: name, handle: h})
	sort.SliceStable(list, func(i, j int) bool { return list[i].prio < list[j].prio })
	r.msgs[msgType] = list
}

// RegisterEnt mirrors serv_ent_mngr_register(ent_type 0..3, prio, fn) @0x599eec.
func (r *registry) RegisterEnt(ent uint, prio uint16, name string, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.ents[ent]
	list = append(list, registration{prio: prio, name: name, handle: h})
	sort.SliceStable(list, func(i, j int) bool { return list[i].prio < list[j].prio })
	r.ents[ent] = list
}

// handleMsg mirrors serv_mngr_handle @0x599368: the vendor walks the whole
// sorted listener chain and ignores each listener's return value.  Go keeps
// the per-listener result only as an aggregate for the FSM, but must still
// run the remaining listeners: returning early here would hide branches that
// the binary always executes (for example a mesh listener rejecting a packet
// before apmngr has added its control elements).
func (r *registry) handleMsg(ctx *Ctx, msgType uint32, req, rsp *capwap.ParsedPacket) bool {
	r.mu.RLock()
	list := r.msgs[msgType]
	r.mu.RUnlock()
	for _, reg := range list {
		// Return values are intentionally ignored: the vendor's
		// serv_mngr_handle has void listeners and treats the message as
		// handled whenever the message manager exists.  A listener that
		// rejects one element reports it through 0x21, not through the
		// dispatcher's result.
		reg.handle(ctx, req, rsp)
	}
	return true
}

// fireEnt runs the listeners for an ent lifecycle event.
func (r *registry) fireEnt(ent uint, ctx *Ctx) bool {
	r.mu.RLock()
	list := r.ents[ent]
	r.mu.RUnlock()
	noop := &capwap.ParsedPacket{}
	for _, reg := range list {
		if !reg.handle(ctx, noop, nil) {
			return false
		}
	}
	return true
}
