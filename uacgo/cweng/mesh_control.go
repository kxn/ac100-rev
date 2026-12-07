package cweng

import (
	"context"
	"encoding/binary"
	"net"
	"sort"
	"time"
	"uacgo/capwap"
)

// Callbacks run with the session locked. QueueAP/QueueSendAP are safe here;
// methods which acquire this session's lock must not be called synchronously.
// Configure returns only policy for this authenticated AP. Authorize must
// explicitly permit the candidate; a discovery or a transport ACK is no grant.
func (e *Engine) RegisterMeshControl(configure func(APStatus) []capwap.Element, authorize func(string, time.Time, string, uint8) bool) {
	e.meshChildAuthorize = authorize
	e.Register(9, 120, "mesh_discovery_database", e.meshDiscoveryReport)
	e.Register(9, 120, "mesh_reoperation", e.meshReoperationReport)
	e.Register(9, 120, "mesh_topology_database", e.meshTopologyReport)
	// _multi_link_pkt_discover_or_join_req_listen@663500 adds WTP Name
	// only for Discovery and Join; Config Status has no such element.
	addName := func(rsp *capwap.ParsedPacket) {
		name := e.ACName
		if name == "" {
			name = "TL-AC100"
		}
		v := append([]byte{0}, []byte(name)...)
		v = append(v, 0)
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x0005, Value: v})
	}
	for _, mt := range []uint32{1, 3} {
		mt := mt
		e.Register(mt, 100, "mesh_wtp_name", func(_ *Ctx, req, rsp *capwap.ParsedPacket) bool {
			addName(rsp)
			if mt != 1 {
				return true
			}
			// _mesh_pkt_discover_req_listen@0x4c0914: when the request has
			// private 0x76 subelement 0x11, answer with a two-byte zero.
			privateElements(req, func(typ uint16, b []byte) {
				if typ != 0x76 {
					return
				}
				rows, err := capwap.ParseVendorList(b)
				if err != nil {
					return
				}
				for _, r := range rows {
					if r.Type == 0x11 {
						rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x0025,
							Value: capwap.VendorEnvelopeValue(0x12345678, 0x76,
								[]capwap.PrivElementValue{{Type: 0x11, Value: []byte{0, 0}}})})
						return
					}
				}
			})
			return true
		})
	}
	e.Register(5, 100, "mesh_configuration", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if configure != nil && ctx.Session.apEntry != nil && ctx.Session.apEntry.HasCapability(44) {
			rsp.Elements = append(rsp.Elements, configure(ctx.Session.statusLocked())...)
		}
		return true
	})
	e.Register(3, 121, "mesh_child_join", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) {
			return true
		}
		// _mesh_pkt_join_req_listen@0x4c1838: after a successful parent AP
		// lookup, private 0x76 subtype 0x10 carries u8 flag + parent MAC.
		// A flag other than 1 or a malformed record is silently ignored;
		// an explicitly refused child gets result code 1 (not 0x15).
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x76 {
				return
			}
			rows, err := capwap.ParseVendorList(b)
			if err != nil {
				return
			}
			for _, r := range rows {
				if r.Type != 0x10 || len(r.Value) != 7 || r.Value[0] != 1 {
					continue
				}
				// The record names the CAP parent of the joining AP, not
				// a child belonging to the sender (4c1838).
				var parent, child [6]byte
				copy(parent[:], r.Value[1:7])
				if ctx.Session.apEntry == nil {
					return
				}
				hw, err := net.ParseMAC(ctx.Session.apEntry.MAC)
				if err != nil {
					setStationResult(rsp, 1)
					return
				}
				copy(child[:], hw)
				permit := false
				if e.MeshChildJoin != nil {
					permit = e.MeshChildJoin(parent, child)
				} else {
					e.meshMu.Lock()
					p, ok := e.meshAPs[net.HardwareAddr(parent[:]).String()]
					permit = ok && p.Parent == "" && p.AP.Online &&
						(ctx.Session.meshParent != nil || time.Since(p.AP.ConnectedAt) >= 11*time.Second)
					e.meshMu.Unlock()
				}
				if !permit {
					setStationResult(rsp, 1)
					return
				}
				e.recordMeshChild(net.HardwareAddr(parent[:]).String(), net.HardwareAddr(child[:]).String())
				return
			}
		})
		return true
	})
	e.Register(9, 120, "mesh_enable", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		// V4 4c2b18: a nonzero report is acted on only when it matches
		// the global switch and the AP's own switch is still off.
		if e.MeshSettings == nil || ctx.Session.meshParent != nil || ctx.Session.apEntry != nil && ctx.Session.apEntry.MeshParent != "" {
			return true
		}
		global, enabled := e.MeshSettings(ctx.Session.statusLocked())
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x76 {
				return
			}
			rows, err := capwap.ParseVendorList(b)
			if err != nil {
				return
			}
			for _, r := range rows {
				if r.Type != 0x15 || len(r.Value) != 2 {
					continue
				}
				if binary.BigEndian.Uint16(r.Value) == 0 {
					continue
				}
				if !global || binary.BigEndian.Uint16(r.Value) != 1 || enabled || ctx.Session.meshEnabledSet && ctx.Session.meshEnabled {
					return
				}
				on := true
				changed := true
				ctx.Session.meshEnabled = on
				ctx.Session.meshEnabledSet = true
				if changed && e.OnMeshEnable != nil {
					e.OnMeshEnable(sessionID(ctx.Session), on)
				}
				if changed && on {
					e.sendMeshEnableRequest(ctx)
				}
				return
			}
		})
		return true
	})
	e.Register(3, 120, "mesh_policy", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) {
			return true
		}
		// _mesh_pkt_join_req_policy_listen@0x4c0a78 reads private 0x76
		// subtype 0x1b: two BE32 words (policy mask, policy) and stores
		// them in the AP DB.  There is no response element.
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x76 {
				return
			}
			rows, err := capwap.ParseVendorList(b)
			if err != nil {
				return
			}
			for _, r := range rows {
				if r.Type != 0x1b || len(r.Value) != 8 {
					continue
				}
				mask := binary.BigEndian.Uint32(r.Value[0:4])
				policy := binary.BigEndian.Uint32(r.Value[4:8])
				if ctx.Session != nil {
					ctx.Session.meshPolicyMask = mask
					ctx.Session.meshPolicy = policy
					e.rememberMeshPolicy(ctx.Session, mask, policy)
				}
				if e.OnMeshPolicy != nil {
					e.OnMeshPolicy(sessionID(ctx.Session), mask, policy)
				}
				return
			}
		})
		return true
	})
	e.Register(9, 120, "mesh_pair_query", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if ctx.Session.apEntry == nil || !ctx.Session.statusLocked().SupportsMeshAutoSwitch() {
			return true
		}
		if e.MeshSettings != nil {
			if global, _ := e.MeshSettings(ctx.Session.statusLocked()); !global {
				return true
			}
		}
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x76 {
				return
			}
			rows, err := capwap.ParseVendorList(b)
			if err != nil {
				return
			}
			for _, r := range rows {
				if r.Type != 12 || len(r.Value) != 7 || r.Value[0]&1 != 0 || meshMAC(r.Value[:6]) == "00:00:00:00:00:00" {
					continue
				}
				s := ctx.Session
				permit := authorize != nil && authorize(sessionID(s), s.Created, meshMAC(r.Value[:6]), r.Value[6])
				// serv_packet_send(...,1) accepts a temporary admission into
				// the normal ACK FIFO, even while another command is active.
				if permit {
					tmp := binary.BigEndian.AppendUint16(nil, 1)
					tmp = append(tmp, r.Value[:6]...)
					tmp = binary.BigEndian.AppendUint32(tmp, 60)
					_, err := e.QueueAP(context.Background(), s.statusLocked(), 7,
						[]capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 20, Value: tmp}})})
					if err != nil {
						e.Events.Event("mesh.temporary_admission_queue_failed", "ap_id", sessionID(s), "error", err.Error())
					}
					// The native listener ignores both send returns. Query result
					// reports policy eligibility, not completion of either ACK.
					if s.apEntry.MeshParent != "" {
						e.meshMu.Lock()
						owner := e.meshAPs[e.meshRootLocked(sessionID(s))].AP
						e.meshMu.Unlock()
						if owner.ID != sessionID(s) && owner.Online {
							_, err = e.QueueAP(context.Background(), owner, 7, []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 20, Value: tmp}})})
							if err != nil {
								e.Events.Event("mesh.temporary_admission_queue_failed", "ap_id", owner.ID, "error", err.Error())
							}
						}
					}
				}
				result := append([]byte{}, r.Value[:6]...)
				code := uint32(1)
				if permit {
					code = 0
				}
				result = binary.BigEndian.AppendUint32(result, code)
				rsp.Elements = append(rsp.Elements, meshControlElement([]capwap.VendorRecord{{Type: 13, Value: result}}))
			}
		})
		return true
	})
}

func (e *Engine) meshDiscoveryReport(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
	s := ctx.Session
	if s == nil || s.apEntry == nil || e.OnMeshDiscovery == nil {
		return true
	}
	b, ok := firstPrivateElement(req, 0x76)
	if !ok {
		return true
	}
	records, err := capwap.ParseVendorList(b)
	if err != nil {
		return true
	}
	var discoveries []MeshDiscovery
	var operations []MeshOperationStatus
	have, statuses := false, false
	for _, record := range records {
		switch record.Type {
		case 1:
			discoveries, err = parseMeshDiscoveries(record.Value)
			have = true
		case 0x16:
			operations, err = parseMeshOperationStatus(record.Value)
			statuses = true
		}
		if err != nil {
			return true
		}
	}
	if have && statuses {
		e.OnMeshDiscovery(s.statusLocked(), discoveries, operations)
	}
	return true
}

func meshControlElement(rows []capwap.VendorRecord) capwap.Element {
	return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x76, []capwap.PrivElementValue{{Type: 0x76, Value: capwap.AssembleVendorList(rows)}})}
}

// sendMeshEnableRequest mirrors mesh_pkt_enable_request_send@4c2278:
// private76/subtype15 is a u16 switch and serv_packet_send(...,1) requires
// an ACK. Queueing preserves order and pins the session in callback context.
func (e *Engine) sendMeshEnableRequest(ctx *Ctx) {
	if ctx == nil || ctx.Session == nil {
		return
	}
	s := ctx.Session
	if ap := s.apEntry; ap == nil || !ap.HasCapability(44) {
		return
	}
	_, err := e.QueueAP(context.Background(), s.statusLocked(), 7,
		[]capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x15, Value: []byte{0, 1}}})})
	if err != nil {
		e.Events.Event("mesh.enable_queue_failed", "ap_id", sessionID(s), "error", err.Error())
	}
}

// Earlier listeners communicate a failed Join through the response result,
// not their Go return value; Mesh policy and child mutation must respect it.
func successfulResponse(rsp *capwap.ParsedPacket) bool {
	if rsp != nil {
		for _, el := range rsp.Elements {
			if el.Type == 0x21 && len(el.Value) == 4 {
				return binary.BigEndian.Uint32(el.Value) == 0
			}
		}
	}
	return true
}

// recordMeshChild mirrors the mesh DB's parent/child relation. The relation
// outlives a CAPWAP session, so it is kept on the Engine rather than Session.
func (e *Engine) recordMeshChild(parent, child string) {
	if parent == "" || child == "" {
		return
	}
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	if e.meshChildren == nil {
		e.meshChildren = make(map[string]map[string]struct{})
	}
	set := e.meshChildren[parent]
	if set == nil {
		set = make(map[string]struct{})
		e.meshChildren[parent] = set
	}
	set[child] = struct{}{}
}

func (e *Engine) meshChildrenFor(parent string) []string {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	set := e.meshChildren[parent]
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for child := range set {
		out = append(out, child)
	}
	sort.Strings(out)
	return out
}
