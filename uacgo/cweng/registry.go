package cweng

import (
	"net"
	"sort"
	"sync"

	"uacgo/capwap"
)

// Handler processes one control message and appends elements to the response
// packet (serv_mngr_handle @0x599368 calls each handler with
// (parsed_pkt, basic, response)).
//
// For REQUEST messages the engine passes Rsp non-nil; handlers add response
// elements. Listener return values do not stop dispatch; response result
// elements determine the FSM CHECK_PASSED/CHECK_FAILED event.
type Handler func(ctx *Ctx, req *capwap.ParsedPacket, rsp *capwap.ParsedPacket) bool

// Ctx carries per-call environment (worker/session) to handlers.
type Ctx struct {
	MeshParent string
	WTPMAC     string
	Peer       *net.UDPAddr // discovery sender, without creating a session
	Session    *Session     // nil for session-less discovery requests
	// Abort is set by a listener that cannot produce a valid response at
	// all (for example AP persistence failure). It is not a general
	// listener result: serv_mngr_handle ignores those and still runs the
	// whole chain.
	Abort bool
}

// registration mirrors serv_msg_mngr_register(msg_type, priority, fn): the
// per-type list is sorted by descending unsigned priority, preserving
// registration order for ties (599ce4/599f74 insert before a smaller value).
type registration struct {
	prio   uint16
	name   string
	handle Handler
	// Original main@40a2c0 registers subsystems in a fixed order. Go's
	// public helper calls can occur in a different order, so retain that
	// order for built-in listeners with equal priority. Zero marks an
	// embedding callback; those retain their own stable registration order.
	sourceOrder uint16
}

func firmwareListenerOrder(name string) uint16 {
	switch name {
	case "apdb_discover", "apdb_join":
		return 100
	case "apmngr_registration", "apmngr_join_response", "apmngr_discovery_roles", "apmngr_cfg_status", "apmngr_echo", "ap_log":
		return 200
	case "multi_link_request", "mesh_wtp_name":
		return 300
	case "radio_observations", "configuration_observations", "configure_observations", "rdmngr_cfg_status", "rdmngr_join":
		return 400
	case "wservice_inventory_fallback", "uac_wserv_cfg_status":
		return 500
	case "uac_wsta_wtp_event":
		return 600
	case "v6_wireless_statistics":
		return 700
	case "apupd_join_confirmation", "apupd_config_update_response", "apupd_image_response", "apupd_sub_image_action", "apupd_image_request":
		return 800
	case "acpdt_discovery", "acpdt_join", "acpdt_configuration":
		return 900
	case "audit_sniffing":
		return 1000
	case "v6_roaming":
		return 1100
	case "high_performance_scan": // tail of the same original roaming listener
		return 1101
	case "v6_balance_discovery":
		return 1200
	case "v6_rrm_neighbors":
		return 1300
	case "mesh_reoperation", "mesh_topology_database", "mesh_configuration", "mesh_child_join", "mesh_enable", "mesh_policy", "mesh_pair_query":
		return 1400
	}
	return 0
}

func registrationBefore(a, b registration) bool {
	if a.prio != b.prio {
		return a.prio > b.prio
	}
	return a.sourceOrder < b.sourceOrder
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
	list = append(list, registration{prio: prio, name: name, handle: h, sourceOrder: firmwareListenerOrder(name)})
	sort.SliceStable(list, func(i, j int) bool { return registrationBefore(list[i], list[j]) })
	r.msgs[msgType] = list
}

// RegisterEnt mirrors serv_ent_mngr_register(ent_type 0..3, prio, fn) @0x599eec.
func (r *registry) RegisterEnt(ent uint, prio uint16, name string, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.ents[ent]
	list = append(list, registration{prio: prio, name: name, handle: h})
	sort.SliceStable(list, func(i, j int) bool { return list[i].prio > list[j].prio })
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
	if msgType == MsgJoin && rsp != nil {
		if ctx.Session != nil {
			ctx.Session.applyJoinTransportParameters(req)
		}
		setStationResult(rsp, 0) // serv_mngr_handle@599368 before all Join listeners
	}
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
		// serv_ent_handle@598998, like the message dispatcher, ignores
		// callback return values and always walks the whole priority list.
		reg.handle(ctx, noop, nil)
	}
	return true
}
