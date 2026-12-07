package cweng

import (
	"fmt"
	"time"
	"uacgo/capwap"
)

func (s *Session) sessionKey() string {
	if s.meshParent != nil {
		return s.meshParent.sessionKey() + "/mesh/" + s.apEntry.MAC
	}
	return s.Addr.String()
}
func (s *Session) transportRoot() *Session {
	for s.meshParent != nil {
		s = s.meshParent
	}
	return s
}

// cw_ac_data_manager_packet_event_process@58b9b8 maps forwarded Image/Reset
// to Config Update for the CAP's FSM. The outer transport still owns its
// send gate and retransmit timeout; the logical child's state is separate.
func meshTransportMessageType(kind uint32) uint32 {
	if kind == 15 || kind == 17 {
		return 7
	}
	return kind
}

// Dispatch before the parent's sequence/FSM processing: public Mesh packets
// carry the child's identity and ordinary inner elements. They must never be
// interpreted as the parent's stations, configuration or command ACKs.
func (e *Engine) handleMeshPublic(parent *Session, req *capwap.ParsedPacket) bool {
	found := false
	privateElements(req, func(typ uint16, b []byte) {
		if typ != 0x75 {
			return
		}
		found = true
		macs, els, err := capwap.ParseMeshPublic(b)
		if err != nil {
			return
		}
		parent.mu.Lock()
		valid := !parent.dead && !parent.databaseDeleted.Load() && parent.State == StateRun && parent.apEntry.HasCapability(44) && parent.meshParent == nil
		parentID := sessionID(parent)
		if e.legacyDTLS != nil && parent.transportGeneration != e.legacyDTLS.Generation(parent.Addr.String()) {
			valid = false
		}
		created := parent.Created
		if valid {
			parent.LastSeen = time.Now()
		}
		parent.mu.Unlock()
		if !valid {
			return
		}
		for _, id := range macs {
			if id == parentID {
				continue
			}
			key := parent.sessionKey() + "/mesh/" + id
			e.mu.Lock()
			child := e.sessions[key]
			e.mu.Unlock()
			deletionReply := child != nil && child.databaseDeleted.Load() && req.Control.MsgType%2 == 0
			if !deletionReply && (e.meshChildAuthorize == nil || !e.meshChildAuthorize(parentID, created, id, 1)) {
				if child != nil {
					child.mu.Lock()
					child.teardown()
					child.mu.Unlock()
				}
				continue
			}
			inner := *req
			inner.Elements = els
			// No nested forwarding or wrapper claims can change the authenticated CAP.
			nested := false
			privateElements(&inner, func(t uint16, _ []byte) { nested = nested || t == 0x75 })
			if nested {
				continue
			}
			if req.Control.MsgType == MsgJoin && child != nil && child.databaseDeleted.Load() {
				e.retireDeletedMeshSession(parent, id)
				child = nil
			}
			if child == nil {
				if req.Control.MsgType != MsgJoin {
					continue
				}
				ap, err := ParseAPEntry(&inner)
				if err != nil || ap.MAC != id || ap.MeshParent != "" && ap.MeshParent != parentID {
					continue
				}
				if len(ap.Capabilities) == 0 && e.apdb != nil {
					e.apdb.ResolveCapabilities(ap)
				}
				// A child cannot overwrite a separately authenticated AP identity.
				if existing := e.findAP(id); existing != nil {
					continue
				}
				child = newSession(parent.Addr, e.acData)
				child.meshParent = parent
				child.apEntry = ap
				child.transportGeneration = parent.transportGeneration
				child.onAPState = e.observeSessionState
				child.onTeardown = e.removeSession
				child.onEntTeardown = e.notifySessionTeardown
				child.onDelete = e.removeSession
				child.onEnterRun = func(s *Session) error {
					if e.OnEntRun != nil {
						return e.OnEntRun(s)
					}
					e.reg.fireEnt(1, &Ctx{Session: s})
					return nil
				}
				child.onEnterReset = func(s *Session) error {
					if e.OnEntReset != nil {
						return e.OnEntReset(s)
					}
					e.reg.fireEnt(2, &Ctx{Session: s})
					return nil
				}
				child.send = func(s *Session, b []byte) error { return e.sendSession(s, b) }
				child.RetransInterval = e.RetransIntervalMs
				child.RetransMax = e.RetransMax
				if err := child.processEvent(&Event{ID: EventDTLSEstab}); err != nil {
					continue
				}
				if !e.registerSession(child) {
					child.mu.Lock()
					child.teardown()
					child.mu.Unlock()
					continue
				}
				go func(s *Session) {
					select {
					case <-parent.closed:
						s.mu.Lock()
						s.teardown()
						s.mu.Unlock()
					case <-s.closed:
					}
				}(child)
			}
			e.handleSessionPacket(child, &inner, inner.Assemble())
		}
	})
	return found
}
func (e *Engine) sendMeshSession(s *Session, b []byte) error {
	if s.dead {
		return fmt.Errorf("Mesh AP session closed")
	}
	p, err := capwap.ParsePacket(b)
	if err != nil {
		return err
	}
	value, err := capwap.AssembleMeshPublic([]string{s.apEntry.MAC}, p.Elements)
	if err != nil {
		return err
	}
	p.Elements = []capwap.Element{meshControlPublicElement(value)}
	root := s.transportRoot()
	root.mu.Lock()
	defer root.mu.Unlock()
	if root.dead || root.State != StateRun {
		return fmt.Errorf("Mesh parent offline")
	}
	return e.sendSession(root, p.Assemble())
}
func meshControlPublicElement(b []byte) capwap.Element {
	return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x75, []capwap.PrivElementValue{{Type: 0x75, Value: b}})}
}

// A forwarded Discovery remains session-less for the child, but its response
// must be wrapped and sent on the authenticated CAP transport, not treated
// as the CAP's own discovery or as a child Join.
func (e *Engine) handleMeshDiscovery(parent *Session, req *capwap.ParsedPacket) bool {
	b, found := firstPrivateElement(req, 0x75)
	if !found {
		return false
	}
	macs, elements, err := capwap.ParseMeshPublic(b)
	if err != nil {
		return true
	}
	parent.mu.Lock()
	valid := !parent.dead && !parent.databaseDeleted.Load() && parent.State == StateRun && parent.apEntry.HasCapability(44) && parent.meshParent == nil
	parentID, created, addr := sessionID(parent), parent.Created, parent.Addr
	if e.legacyDTLS != nil && parent.transportGeneration != e.legacyDTLS.Generation(addr.String()) {
		valid = false
	}
	parent.mu.Unlock()
	if !valid {
		return true
	}
	for _, id := range macs {
		if id == parentID || e.meshChildAuthorize == nil || !e.meshChildAuthorize(parentID, created, id, 1) {
			continue
		}
		inner := *req
		inner.Elements = elements
		if _, nested := firstPrivateElement(&inner, 0x75); nested {
			continue
		}
		entry, err := ParseAPEntry(&inner)
		if err != nil || entry.MAC != "" && entry.MAC != id || entry.MeshParent != "" && entry.MeshParent != parentID {
			continue
		}
		rsp, _ := capwap.NewParsedPacket(capwap.MsgDiscoveryResponse)
		rsp.Header.Rid = 0
		rsp.Header.Wbid = 1
		rsp.Header.T = 1
		rsp.Control.SeqNum = req.Control.SeqNum
		e.reg.handleMsg(&Ctx{Peer: addr, MeshParent: parentID, WTPMAC: id}, capwap.MsgDiscoveryRequest, &inner, rsp)
		wrapped, err := capwap.AssembleMeshPublic([]string{id}, rsp.Elements)
		if err != nil {
			continue
		}
		rsp.Elements = []capwap.Element{meshControlPublicElement(wrapped)}
		parent.mu.Lock()
		_ = e.sendSession(parent, rsp.Assemble())
		parent.mu.Unlock()
	}
	return true
}
