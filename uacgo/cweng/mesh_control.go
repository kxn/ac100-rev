package cweng

import (
	"context"
	"encoding/binary"
	"net"
	"sort"
	"strings"
	"time"
	"uacgo/capwap"
)

// Callbacks run with the session locked and must not call Engine methods.
// Configure returns only policy for this authenticated AP. Authorize must
// explicitly permit the candidate; a discovery or a transport ACK is no grant.
func (e *Engine) RegisterMeshControl(configure func(APStatus) []capwap.Element, authorize func(string, time.Time, string, uint8) bool) {
	e.meshChildAuthorize = authorize
	// _multi_link_pkt_discover_or_join_req_listen @0x463500 runs for msg1/3
	// at priority 100 and adds the same public WTP Name (0x05) as Config
	// Status.  The live V4 Join response carries it.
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
		// _mesh_pkt_config_status_req_listen @0x4c0628 always adds public
		// WTP Name (0x05): priority byte + AC name + NUL.  The live V4 Join
		// response carries 00 54 4c 2d 41 43 31 30 30 00 ("TL-AC100").
		addName(rsp)
		if configure != nil && ctx.Session.apEntry != nil && ctx.Session.apEntry.HasCapability(44) {
			rsp.Elements = append(rsp.Elements, configure(APStatus{ID: sessionID(ctx.Session), Model: ctx.Session.apEntry.Model, HardwareVersion: ctx.Session.apEntry.HardwareVersion, GeneralCapabilities: ctx.Session.apEntry.GeneralCapabilities, SubCapabilities: ctx.Session.apEntry.SubCapabilities})...)
		}
		return true
	})
	e.Register(3, 121, "mesh_child_join", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		// _mesh_pkt_join_req_listen@0x4c1838: after a successful parent AP
		// lookup, private 0x76 subtype 0x10 carries u8 flag + child MAC.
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
				var parent, child [6]byte
				if ctx.Session != nil && ctx.Session.apEntry != nil {
					if hw, err := net.ParseMAC(ctx.Session.apEntry.MAC); err == nil {
						copy(parent[:], hw)
					}
				}
				copy(child[:], r.Value[1:7])
				permit := false
				if e.MeshChildJoin != nil {
					permit = e.MeshChildJoin(parent, child)
				} else {
					permit = e.meshChildRunning(child)
				}
				if !permit {
					setStationResult(rsp, 1)
					return
				}
				childID := net.HardwareAddr(child[:]).String()
				if ctx.Session != nil {
					if ctx.Session.meshChildren == nil {
						ctx.Session.meshChildren = map[string]struct{}{}
					}
					ctx.Session.meshChildren[childID] = struct{}{}
				}
				e.recordMeshChild(sessionID(ctx.Session), childID)
				return
			}
		})
		return true
	})
	e.Register(9, 120, "mesh_enable", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		// _mesh_pkt_wtp_event_req_listen@0x4c2520: 0x76/0x15 carries the
		// desired mesh switch.  Zero is illegal; a changed value flips the
		// AP mesh switch.  There is no response element.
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
				on := true
				changed := !ctx.Session.meshEnabledSet || ctx.Session.meshEnabled != on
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
		if ctx.Session.apEntry == nil || !ctx.Session.apEntry.HasCapability(44) {
			return true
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
				// The original sends a 60-second temporary admission to the parent before
				// answering permission. Never interrupt a tracked configuration request.
				if permit {
					seq, available := s.reserveMeshTemporarySequence()
					permit = available
					if permit {
						tmp := binary.BigEndian.AppendUint16(nil, 1)
						tmp = append(tmp, r.Value[:6]...)
						tmp = binary.BigEndian.AppendUint32(tmp, 60)
						p, _ := capwap.NewParsedPacket(7)
						p.Control.SeqNum = seq
						p.Header.Rid = 1
						p.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 20, Value: tmp}})}
						permit = e.sendSession(s, p.Assemble()) == nil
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

// meshChildRunning is the default child-join gate: the vendor first looks up
// the parent and child in the AP DB.  A child that is not a running CAPWAP AP
// is refused with result code 1; there is no separate mesh DB in uacgo.
func (e *Engine) meshChildRunning(mac [6]byte) bool {
	id := net.HardwareAddr(mac[:]).String()
	for _, s := range e.sessionList() {
		// The caller may already hold the current session's mutex (the
		// mesh child-join handler runs under handleSessionPacket).  Never
		// block on another session here; a busy session is not evidence
		// that its AP is running.
		if !s.mu.TryLock() {
			continue
		}
		apID := sessionID(s)
		if s.apEntry != nil && s.apEntry.MAC != "" {
			apID = s.apEntry.MAC
		}
		running := !s.dead && s.State == StateRun
		s.mu.Unlock()
		if strings.EqualFold(apID, id) {
			return running
		}
	}
	return false
}

func meshControlElement(rows []capwap.VendorRecord) capwap.Element {
	return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x76, []capwap.PrivElementValue{{Type: 0x76, Value: capwap.AssembleVendorList(rows)}})}
}

// Called with the logical AP locked; serialize temporary admissions against
// every tracked command on the shared CAP transport.
func (s *Session) reserveMeshTemporarySequence() (uint8, bool) {
	root := s.transportRoot()
	if root != s {
		root.mu.Lock()
		defer root.mu.Unlock()
	}
	if root.dead || len(root.commandGate) > 0 || len(root.pending) > 0 || len(s.pending) > 0 {
		return 0, false
	}
	root.OutSeq++
	if root.OutSeq == 0 {
		root.OutSeq = 1
	}
	s.OutSeq = root.OutSeq
	return s.OutSeq, true
}

// sendMeshEnableRequest mirrors mesh_pkt_enable_request_send@0x4c2278:
// msg 7, 0x25/0x76/0x15, one-byte desired switch.  The original uses
// serv_packet_send(...,1); we use the unacknowledged Send path.
func (e *Engine) sendMeshEnableRequest(ctx *Ctx) {
	if ctx == nil || ctx.Session == nil {
		return
	}
	if ap := ctx.Session.apEntry; ap == nil || !ap.HasCapability(44) {
		return
	}
	value := capwap.VendorEnvelopeValue(0x12345678, 0x76,
		[]capwap.PrivElementValue{{Type: 0x15, Value: []byte{0, 1}}})
	id := sessionID(ctx.Session)
	// handleSessionPacket holds the session mutex for the whole dispatch,
	// and Engine.Send resolves the session by locking it.  Send from a
	// separate goroutine so the receive path cannot deadlock on itself.
	go func() {
		sendCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = e.Send(sendCtx, id, 7,
			[]capwap.Element{{Type: 0x0025, Value: value}})
	}()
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
