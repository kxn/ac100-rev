package cweng

import (
	"encoding/binary"
	"net"
	"uacgo/capwap"
)

// serv_mngr_handle_for_child@598a54 runs before the parent msg9 listeners.
// Private76/sub4 is MAC6 + ordinary CAPWAP TLVs, not public75 forwarding.
// The CAP has already completed the wireless child's attach: a successful
// synthetic Join goes straight to RUN and its response is private76/sub5.
// Prepare without the CAP mutex: child callbacks and command workers can
// acquire that mutex, so CAP -> child locking would invert their lock order.
func (e *Engine) preparePrivateMeshEvent(parent *Session, req *capwap.ParsedPacket) []capwap.Element {
	if req.Control.MsgType != 9 {
		return nil
	}
	b, ok := firstPrivateElement(req, 0x76)
	if !ok {
		return nil
	}
	rows, err := capwap.ParseVendorList(b)
	if err != nil {
		return nil
	}
	parent.mu.Lock()
	valid := !parent.dead && !parent.databaseDeleted.Load() && parent.State == StateRun && parent.meshParent == nil &&
		parent.apEntry != nil && parent.apEntry.HasCapability(44) &&
		parent.VerifySeqWindow(req.Control.SeqNum) && !parent.DuplicateReq(req.Control.SeqNum) && parent.gate(9) == nil
	if e.legacyDTLS != nil && parent.transportGeneration != e.legacyDTLS.Generation(parent.Addr.String()) {
		valid = false
	}
	parentID, epoch := sessionID(parent), parent.Created
	parent.mu.Unlock()
	if !valid {
		return nil
	}
	for _, row := range rows {
		if row.Type != 4 {
			continue
		}
		if len(row.Value) < 6 {
			return nil
		}
		id := net.HardwareAddr(row.Value[:6]).String()
		if row.Value[0]&1 != 0 || id == "00:00:00:00:00:00" || id == parentID {
			return nil
		}
		els, err := capwap.ParseElements(row.Value, 6, len(row.Value)-6)
		if err != nil {
			return nil
		}
		inner, _ := capwap.NewParsedPacket(MsgJoin)
		inner.Elements = els
		// A child cannot introduce another transport wrapper or recursively
		// join another child using the CAP's authenticated identity.
		if _, nested := firstPrivateElement(inner, 0x75); nested {
			return nil
		}
		ap, err := ParseAPEntry(inner)
		rsp, _ := capwap.NewParsedPacket(MsgJoin + 1)
		setStationResult(rsp, 1)
		if err != nil || ap.MAC != "" && ap.MAC != id || ap.MeshParent != "" && ap.MeshParent != parentID ||
			e.meshChildAuthorize == nil || !e.meshChildAuthorize(parentID, epoch, id, 1) {
			return privateMeshJoinResponse(row.Value[:6], rsp)
		}
		ap.MAC, ap.MeshParent = id, parentID
		e.retireDeletedMeshSession(parent, id)
		if existing := e.findAP(id); existing != nil {
			existing.mu.Lock()
			owned := existing.meshParent == parent
			if owned {
				existing.teardown()
			}
			existing.mu.Unlock()
			if !owned {
				return privateMeshJoinResponse(row.Value[:6], rsp)
			}
		}
		child := newSession(parent.Addr, e.acData)
		child.meshParent, child.apEntry = parent, ap
		child.transportGeneration = parent.transportGeneration
		child.RetransInterval, child.RetransMax = e.RetransIntervalMs, e.RetransMax
		child.onAPState, child.onTeardown, child.onDelete = e.observeSessionState, e.removeSession, e.removeSession
		// The private76 sidecar has no original CAPWAP FSM/session and
		// acquires no transport occupancy or separate ent0 notification.
		child.send = func(s *Session, b []byte) error { return e.sendSession(s, b) }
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
		child.State = StateJoinWait
		if !e.registerSession(child) {
			return privateMeshJoinResponse(row.Value[:6], rsp)
		}
		child.mu.Lock()
		ctx := &Ctx{Session: child}
		rsp, _ = capwap.NewParsedPacket(MsgJoin + 1)
		e.reg.handleMsg(ctx, MsgJoin, inner, rsp)
		if ctx.Abort || !successfulResponse(rsp) {
			if ctx.Abort {
				rsp, _ = capwap.NewParsedPacket(MsgJoin + 1)
				setStationResult(rsp, 1)
			}
			child.teardown()
			child.mu.Unlock()
			return privateMeshJoinResponse(row.Value[:6], rsp)
		}
		child.State = StateConfigure
		child.expectedChecksum = e.configChecksum(id)
		checksum, haveChecksum := firstPrivateElement(inner, 0x41)
		if sum, parseErr := capwap.ParsePrivAPConfigChecksum(checksum); haveChecksum && parseErr == nil {
			child.multiLinkChecksumChanged(sum)
		} else {
			haveChecksum = false
			child.multiChanged = true
		}
		_ = child.enterRun()
		child.State = StateRun
		// This logical connection is watched by the CAP; it has no separate
		// Echo timer. Ordinary forwarded reports still use the same session.
		if ap.ProductType == 1 {
			if haveChecksum {
				code := uint32(2)
				if child.multiLink == 1 {
					code = 3
					if child.multiChanged {
						code = 4
					}
				}
				rsp.Elements = append(rsp.Elements, vendorElement(0x40, capwap.AppendUint32BE(nil, code)))
			}
			child.multiChanged = true
			e.setMultiLinkChanged(id, true)
		}
		child.mu.Unlock()
		go func() {
			select {
			case <-parent.closed:
				child.mu.Lock()
				child.teardown()
				child.mu.Unlock()
			case <-child.closed:
			}
		}()
		return privateMeshJoinResponse(row.Value[:6], rsp)
	}
	// With no sub4, op1 of sub7 removes existing children. The topology
	// record is op8 + count16 + 38 bytes/node on the wire (not C's 64).
	for _, row := range rows {
		if row.Type != 7 || len(row.Value) < 3 || row.Value[0] != 1 {
			continue
		}
		nodes, err := parseMeshNodes(row.Value[1:])
		if err != nil {
			return nil
		}
		for _, node := range nodes {
			if child := e.findAP(node.MAC); child != nil {
				child.mu.Lock()
				if child.meshParent == parent {
					_ = child.enterReset()
					child.delete()
				}
				child.mu.Unlock()
			}
		}
		break
	}
	return nil
}

func privateMeshJoinResponse(mac []byte, rsp *capwap.ParsedPacket) []capwap.Element {
	value := append([]byte{}, mac...)
	for _, el := range rsp.Elements {
		value = binary.BigEndian.AppendUint16(value, el.Type)
		value = binary.BigEndian.AppendUint16(value, uint16(len(el.Value)))
		value = append(value, el.Value...)
	}
	return []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 5, Value: value}})}
}
