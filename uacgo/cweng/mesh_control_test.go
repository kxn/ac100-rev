package cweng

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestMeshPairTemporaryAdmissionPrecedesPermission(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry = &APEntry{MAC: "02:00:00:00:00:01", MeshDevice: true, GeneralCapabilities: []uint32{0, 1 << 12}}
	permit := true
	e.RegisterMeshControl(nil, func(ap string, c time.Time, mac string, k uint8) bool {
		return permit && ap == s.apEntry.MAC && c == s.Created && mac == "02:00:00:00:00:02" && k == 1
	})
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 12, Value: []byte{2, 0, 0, 0, 0, 2, 1}}})}
	// An already active request delays the temporary admission, not permission.
	first, err := e.QueueAP(context.Background(), s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	for _, allow := range []bool{true, false} {
		permit = allow
		rsp, _ := capwap.NewParsedPacket(10)
		s.mu.Lock()
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
		s.mu.Unlock()
		rows, err := capwap.ParseVendorList(rsp.Elements[0].Value[10:])
		if err != nil || len(rows) != 1 || rows[0].Type != 13 || (binary.BigEndian.Uint32(rows[0].Value[6:]) == 0) != allow {
			t.Fatal(rows, err)
		}
	}
	select {
	case <-sent:
		t.Fatal("temporary admission bypassed active command")
	default:
	}
	ackQueued(t, e, s, p)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err = first.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case p = <-sent:
	case <-ctx.Done():
		t.Fatal("temporary admission was not queued")
	}
	rows, err := capwap.ParseVendorList(p.Elements[0].Value[10:])
	if err != nil || len(rows) != 1 || rows[0].Type != 20 || len(rows[0].Value) != 12 || binary.BigEndian.Uint16(rows[0].Value) != 1 || binary.BigEndian.Uint32(rows[0].Value[8:]) != 60 {
		t.Fatal(rows, err)
	}
	ackQueued(t, e, s, p)
}

func TestMeshPairPolicyReplySurvivesTemporaryQueueFailure(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry = &APEntry{MAC: "02:00:00:00:00:01", MeshDevice: true, GeneralCapabilities: []uint32{0, 1 << 12}}
	e.SetResourceLimits(16, 1)
	e.RegisterMeshControl(nil, func(string, time.Time, string, uint8) bool { return true })
	if _, err := e.QueueAP(context.Background(), s.statusLocked(), 7, nil); err != nil {
		t.Fatal(err)
	}
	first := <-sent
	if _, err := e.QueueAP(context.Background(), s.statusLocked(), 7, nil); err != nil {
		t.Fatal(err)
	}
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 12, Value: []byte{2, 0, 0, 0, 0, 2, 1}}})}
	rsp, _ := capwap.NewParsedPacket(10)
	s.mu.Lock()
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	s.mu.Unlock()
	rows, err := capwap.ParseVendorList(rsp.Elements[0].Value[10:])
	if err != nil || len(rows) != 1 || rows[0].Type != 13 || binary.BigEndian.Uint32(rows[0].Value[6:]) != 0 {
		t.Fatal("native policy result was replaced by queue completion", rows, err)
	}
	ackQueued(t, e, s, first)
	ackQueued(t, e, s, <-sent)
}

func TestMeshConfigStatusDoesNotUseDiscoveryOnlyWTPName(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.RegisterMeshControl(nil, nil)
	req, _ := capwap.NewParsedPacket(5)
	rsp, _ := capwap.NewParsedPacket(6)
	e.reg.handleMsg(&Ctx{Session: s}, 5, req, rsp)
	for _, el := range rsp.Elements {
		if el.Type == 5 {
			t.Fatal("discovery/Join-only WTP Name inserted into Config Status")
		}
	}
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
	s.apEntry.MAC = "02:00:00:00:00:09"
	// Real Join parses subtype0x10 into APEntry before listener dispatch.
	s.apEntry.MeshParent = "02:01:02:03:04:05"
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
	if children := e.meshChildrenFor("02:01:02:03:04:05"); len(children) != 1 || children[0] != s.apEntry.MAC {
		t.Fatalf("Join parent MAC was interpreted as a child: %+v", children)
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
	e.MeshSettings = func(APStatus) (bool, bool) { return true, false }
	var got bool
	e.OnMeshEnable = func(ap string, enabled bool) { got = enabled }
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x15, Value: []byte{0, 1}}})}
	rsp, _ := capwap.NewParsedPacket(10)
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	if !got || !s.meshEnabledSet || !s.meshEnabled {
		t.Fatalf("mesh enable not dispatched: got=%v set=%v enabled=%v", got, s.meshEnabledSet, s.meshEnabled)
	}
	want := meshControlElement([]capwap.VendorRecord{{Type: 0x15, Value: []byte{0, 1}}}).Value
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

func TestMeshEnableRequiresGlobalMatchAndRequestsACK(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	s.RetransInterval = 15
	s.RetransMax = 1
	e.RegisterMeshControl(nil, nil)
	global, enabled := false, false
	e.MeshSettings = func(APStatus) (bool, bool) { return global, enabled }
	notify := func(v byte) {
		s.mu.Lock()
		defer s.mu.Unlock()
		req, _ := capwap.NewParsedPacket(9)
		req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x15, Value: []byte{0, v}}})}
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, nil)
	}
	notify(1)
	global = true
	notify(2)
	enabled = true
	notify(1)
	if len(sent) != 0 || s.meshEnabledSet {
		t.Fatal("global mismatch or already-enabled AP accepted")
	}
	enabled = false
	notify(1)
	p := <-sent
	select {
	case retry := <-sent:
		if retry.Control.SeqNum != p.Control.SeqNum {
			t.Fatal("Mesh enable retransmit lost sequence")
		}
	case <-time.After(time.Second):
		t.Fatal("Mesh enable used one-way delivery instead of request")
	}
	s.mu.Lock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = p.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	s.acknowledge(ack)
	s.mu.Unlock()
}

func TestFailedJoinDoesNotChangeMeshPolicyOrChildren(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.MeshChildJoin = func([6]byte, [6]byte) bool { t.Fatal("failed Join reached child mutation"); return true }
	e.RegisterMeshControl(nil, nil)
	req, _ := capwap.NewParsedPacket(3)
	req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 0x1b, Value: []byte{0, 0, 0, 1, 0, 0, 0, 2}}, {Type: 0x10, Value: []byte{1, 2, 0, 0, 0, 0, 2}}})}
	rsp, _ := capwap.NewParsedPacket(4)
	rsp.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 1}}}
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	if s.meshPolicyMask != 0 || len(s.meshChildren) != 0 {
		t.Fatal("failed Join changed Mesh DB")
	}
}
