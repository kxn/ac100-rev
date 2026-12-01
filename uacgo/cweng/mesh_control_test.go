package cweng

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestMeshPairTemporaryAdmissionPrecedesPermission(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry = &APEntry{MAC: "02:00:00:00:00:01", GeneralCapabilities: []uint32{0, 1 << 12}}
	permit := true
	e.RegisterMeshControl(nil, func(ap string, c time.Time, mac string, k uint8) bool {
		return permit && ap == s.apEntry.MAC && c == s.Created && mac == "02:00:00:00:00:02" && k == 1
	})
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 12, Value: []byte{2, 0, 0, 0, 0, 2, 1}}})}
	for _, allow := range []bool{true, false} {
		permit = allow
		rsp, _ := capwap.NewParsedPacket(10)
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
		if allow {
			p := <-sent
			if p.Control.MsgType != 7 {
				t.Fatal(p)
			}
			rows, err := capwap.ParseVendorList(p.Elements[0].Value[10:])
			if err != nil || len(rows) != 1 || rows[0].Type != 20 || len(rows[0].Value) != 12 || binary.BigEndian.Uint16(rows[0].Value) != 1 || binary.BigEndian.Uint32(rows[0].Value[8:]) != 60 {
				t.Fatal(rows, err)
			}
		} else {
			select {
			case <-sent:
				t.Fatal("denied candidate received temporary grant")
			default:
			}
		}
		rows, err := capwap.ParseVendorList(rsp.Elements[0].Value[10:])
		if err != nil || len(rows) != 1 || rows[0].Type != 13 || len(rows[0].Value) != 10 || (binary.BigEndian.Uint32(rows[0].Value[6:]) == 0) != allow {
			t.Fatal(rows, err)
		}
	}
	// A concurrent tracked request cannot be displaced by unsolicited admission.
	permit = true
	s.pending = map[uint8]*pendingCommand{1: {}}
	rsp, _ := capwap.NewParsedPacket(10)
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	rows, _ := capwap.ParseVendorList(rsp.Elements[0].Value[10:])
	if binary.BigEndian.Uint32(rows[0].Value[6:]) != 1 {
		t.Fatal("pending configuration displaced")
	}
	delete(s.pending, 1)
}

func TestMeshConfigStatusAddsWTPName(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.ACName = "TL-AC100"
	e.RegisterMeshControl(nil, nil)
	req, _ := capwap.NewParsedPacket(5)
	rsp, _ := capwap.NewParsedPacket(6)
	e.reg.handleMsg(&Ctx{Session: s}, 5, req, rsp)
	for _, el := range rsp.Elements {
		if el.Type != 0x0005 {
			continue
		}
		want := []byte{0, 'T', 'L', '-', 'A', 'C', '1', '0', '0', 0}
		if string(el.Value) != string(want) {
			t.Fatalf("WTP name = %x, want %x", el.Value, want)
		}
		return
	}
	t.Fatal("Config Status missing public WTP Name 0x05")
}

func TestMeshJoinAddsWTPName(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.ACName = "TL-AC100"
	e.RegisterMeshControl(nil, nil)
	req, _ := capwap.NewParsedPacket(3)
	rsp, _ := capwap.NewParsedPacket(4)
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	for _, el := range rsp.Elements {
		if el.Type == 0x0005 {
			want := []byte{0, 'T', 'L', '-', 'A', 'C', '1', '0', '0', 0}
			if string(el.Value) != string(want) {
				t.Fatalf("join WTP name = %x, want %x", el.Value, want)
			}
			return
		}
	}
	t.Fatal("Join response missing public WTP Name 0x05")
}

func TestMeshDiscoveryAcknowledgesSubtype11(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.ACName = "TL-AC100"
	e.RegisterMeshControl(nil, nil)
	req, _ := capwap.NewParsedPacket(1)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x11}})}
	rsp, _ := capwap.NewParsedPacket(2)
	e.reg.handleMsg(&Ctx{Session: s}, 1, req, rsp)
	for _, el := range rsp.Elements {
		if el.Type != 0x0025 || len(el.Value) != 12 || binary.BigEndian.Uint16(el.Value[6:]) != 0x11 || binary.BigEndian.Uint16(el.Value[10:]) != 0 {
			continue
		}
		return
	}
	t.Fatalf("discovery missing mesh 0x76 subtype 0x11 ack: %+v", rsp.Elements)
}

func TestMeshChildJoinRefusedGetsResultCodeOne(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.RegisterMeshControl(nil, nil)
	e.MeshChildJoin = func(parent, child [6]byte) bool { return false }
	child := [6]byte{0x02, 1, 2, 3, 4, 5}
	req, _ := capwap.NewParsedPacket(3)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x10, Value: append([]byte{1}, child[:]...)}})}
	rsp, _ := capwap.NewParsedPacket(4)
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	found := false
	for _, el := range rsp.Elements {
		if el.Type == 0x21 && len(el.Value) == 4 && binary.BigEndian.Uint32(el.Value) == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("refused child join missing result 1: %+v", rsp.Elements)
	}
	e.MeshChildJoin = func(parent, child [6]byte) bool { return true }
	rsp2, _ := capwap.NewParsedPacket(4)
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp2)
	for _, el := range rsp2.Elements {
		if el.Type == 0x21 && len(el.Value) == 4 && binary.BigEndian.Uint32(el.Value) == 1 {
			t.Fatalf("permitted child join got refusal: %+v", rsp2.Elements)
		}
	}
	if _, ok := s.meshChildren["02:01:02:03:04:05"]; !ok {
		t.Fatalf("permitted child not recorded: %+v", s.meshChildren)
	}
}

func TestMeshPolicyDispatchesSubtype1b(t *testing.T) {
	e, s, _ := requestTestSession(t)
	var gotMask, gotPolicy uint32
	e.OnMeshPolicy = func(ap string, mask, policy uint32) { gotMask, gotPolicy = mask, policy }
	e.RegisterMeshControl(nil, nil)
	req := &capwap.ParsedPacket{Control: capwap.ControlHeader{MsgType: 3}}
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x1b, Value: []byte{0, 0, 0, 7, 0, 0, 0, 9}}})}
	rsp := &capwap.ParsedPacket{Control: capwap.ControlHeader{MsgType: 4}}
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	if gotMask != 7 || gotPolicy != 9 {
		t.Fatalf("mesh policy = %d/%d, want 7/9", gotMask, gotPolicy)
	}
	if s.meshPolicyMask != 7 || s.meshPolicy != 9 {
		t.Fatalf("mesh policy not stored: %d/%d", s.meshPolicyMask, s.meshPolicy)
	}
}

func TestMeshChildJoinWithoutRunningAPIsRefused(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.RegisterMeshControl(nil, nil)
	req := &capwap.ParsedPacket{Control: capwap.ControlHeader{MsgType: 3}}
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x10, Value: []byte{1, 2, 0, 0, 0, 0, 1}}})}
	rsp := &capwap.ParsedPacket{Control: capwap.ControlHeader{MsgType: 4}}
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	for _, el := range rsp.Elements {
		if el.Type == 0x21 && len(el.Value) == 4 && binary.BigEndian.Uint32(el.Value) == 1 {
			return
		}
	}
	t.Fatalf("missing child-join refusal: %+v", rsp.Elements)
}

func TestMeshEnableSubtype15UpdatesState(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry = &APEntry{GeneralCapabilities: []uint32{0, 1 << 12}}
	e.RegisterMeshControl(nil, nil)
	var got bool
	e.OnMeshEnable = func(ap string, enabled bool) { got = enabled }
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x15, Value: []byte{0, 1}}})}
	rsp, _ := capwap.NewParsedPacket(10)
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	if !got || !s.meshEnabledSet || !s.meshEnabled {
		t.Fatalf("mesh enable not dispatched: got=%v set=%v enabled=%v", got, s.meshEnabledSet, s.meshEnabled)
	}
	want := capwap.VendorEnvelopeValue(0x12345678, 0x76, []capwap.PrivElementValue{{Type: 0x15, Value: []byte{0, 1}}})
	select {
	case p := <-sent:
		if p.Control.MsgType != 7 {
			t.Fatalf("mesh enable request type = %d", p.Control.MsgType)
		}
		for _, el := range p.Elements {
			if el.Type == 0x0025 && bytes.Equal(el.Value, want) {
				return
			}
		}
		t.Fatalf("mesh enable request payload = %+v", p.Elements)
	case <-time.After(time.Second):
		t.Fatal("mesh enable request not sent")
	}
}

func TestMeshChildRunningDoesNotBlockOnHeldSession(t *testing.T) {
	e, _, _ := requestTestSession(t)
	child := newSession(&net.UDPAddr{IP: net.IPv4(192, 0, 2, 99), Port: 12001}, e.acData)
	child.apEntry = &APEntry{MAC: "02:00:00:00:00:99"}
	child.State = StateRun
	e.sessions[child.Addr.String()] = child
	child.mu.Lock()
	done := make(chan bool, 1)
	go func() { done <- e.meshChildRunning([6]byte{2, 0, 0, 0, 0, 0x99}) }()
	select {
	case got := <-done:
		child.mu.Unlock()
		if got {
			t.Fatal("busy session reported as running")
		}
	case <-time.After(500 * time.Millisecond):
		child.mu.Unlock()
		t.Fatal("meshChildRunning blocked on a held session")
	}
}

func TestMeshEnableRequestDoesNotBlockOnSessionLock(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry = &APEntry{GeneralCapabilities: []uint32{0, 1 << 12}}
	s.mu.Lock()
	done := make(chan struct{})
	go func() {
		e.sendMeshEnableRequest(&Ctx{Session: s})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		s.mu.Unlock()
		t.Fatal("sendMeshEnableRequest blocked while the session was locked")
	}
	s.mu.Unlock()
	select {
	case p := <-sent:
		if p.Control.MsgType != 7 {
			t.Fatalf("mesh enable request type = %d", p.Control.MsgType)
		}
	case <-time.After(time.Second):
		t.Fatal("mesh enable request not sent after unlock")
	}
}

func TestMeshChildRelationsPersistPerParent(t *testing.T) {
	e := &Engine{}
	parent := "3c:06:a7:af:36:b3"
	childA := "02:01:02:03:04:05"
	childB := "02:01:02:03:04:06"
	e.recordMeshChild(parent, childA)
	e.recordMeshChild(parent, childB)
	e.recordMeshChild(parent, childA)
	got := e.meshChildrenFor(parent)
	if len(got) != 2 || got[0] != childA || got[1] != childB {
		t.Fatalf("mesh children = %v", got)
	}
	if children := e.meshChildrenFor("3c:06:a7:95:93:a1"); len(children) != 0 {
		t.Fatalf("unexpected children for other parent: %v", children)
	}
}

func TestMeshEnableRejectsWrongWidthAndZero(t *testing.T) {
	for _, val := range [][]byte{{1}, {0, 0}} {
		e, s, _ := requestTestSession(t)
		e.RegisterMeshControl(nil, nil)
		req, _ := capwap.NewParsedPacket(9)
		req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x15, Value: val}})}
		rsp, _ := capwap.NewParsedPacket(10)
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
		if s.meshEnabledSet {
			t.Fatalf("accepted invalid mesh enable %x", val)
		}
	}
}
