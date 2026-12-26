package cweng

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

type v4FixtureIdentity struct{ fixtureIdentity }

func (v4FixtureIdentity) ControlAddress() ([4]byte, uint16) {
	return [4]byte{192, 168, 1, 253}, 1
}

func TestV4FixtureResponses(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterAttachHandlers(v4FixtureIdentity{})
	go e.Run()
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: e.LocalPort()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	read := func() []byte {
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 65536)
		n, err := c.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		return b[:n]
	}
	cases := []struct {
		name, req string
		seq       byte
		types     []uint16
	}{
		{"discovery", "cw_dis_req_0074f340.bin", 1, []uint16{0x25, 4, 1, 0x418, 0x418, 0xa}},
		{"join", "cw_join_req_0074f150.bin", 2, []uint16{0x21, 4, 1, 0x35, 0x1e, 0xa, 0x418, 0x418, 0x32, 0x25}},
		{"config", "cw_cfg_req_0074ef5c.bin", 3, []uint16{0x10, 0x28, 2, 0xc, 0x25}},
		{"cse", "cw_cse_req_0074ee9c.bin", 4, nil},
	}
	for _, tc := range cases {
		writeUDP(t, c, withSeq(t, tc.req, tc.seq), uint16(tc.seq))
		got, err := capwap.ParsePacket(read())
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Elements) != len(tc.types) {
			t.Fatalf("%s elements=%d want %d", tc.name, len(got.Elements), len(tc.types))
		}
		for i, el := range got.Elements {
			if el.Type != tc.types[i] {
				t.Fatalf("%s element%d type=%x want%x", tc.name, i, el.Type, tc.types[i])
			}
			if el.Type == 0xa && binary.BigEndian.Uint16(el.Value[4:]) != map[string]uint16{"discovery": 0, "join": 0}[tc.name] {
				t.Fatal("control address WTP count confused with UDP port")
			}
		}
		privateElements(got, func(typ uint16, b []byte) {
			if typ == 0 || typ == 0x12 || typ == 0x27 || typ == 0x30 || typ == 5 {
				t.Fatalf("%s leaked .data test-only field %x", tc.name, typ)
			}
			if typ == 0x26 && !bytes.Equal(b, []byte{0, 0, 0, 0x6f, 0, 0, 0, 0x2e}) {
				t.Fatal("production software switch baseline differs")
			}
		})
	}
}

func TestV4ConfigStatusDeletesReportedWLANsWithoutDesiredProvider(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.V4WLANEntries = func() []capwap.PrivWlanEntry { return nil }
	e.RegisterAttachHandlers(v4FixtureIdentity{})
	go e.Run()
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: e.LocalPort()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	read := func() []byte {
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 65536)
		n, err := c.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		return b[:n]
	}
	c.Write(withSeq(t, "cw_join_req_0074f150.bin", 2))
	read()
	c.Write(configWithWLANReport(t, 3, staleWLANReport()))
	pkt, err := capwap.ParsePacket(read())
	if err != nil {
		t.Fatal(err)
	}
	v := privFromEnvelope(t, pkt, 0x1e)
	if v == nil {
		t.Fatal("reported legacy WLAN must be deleted independently of the desired provider")
	}
	l, err := capwap.ParsePrivWlanList(v)
	if err != nil {
		t.Fatal(err)
	}
	if l.A != 2 || l.B != 1 || len(l.Entries) != 1 {
		t.Fatalf("reported WLAN delete list = %+v, want A=2 B=1", l)
	}
}

func TestV4JoinACInfoUsesSuppliedMAC(t *testing.T) {
	mac := [6]byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	for _, env := range v4JoinEnvelopes(mac, []uint32{0, 0, 0x400}) {
		if len(env) >= 6 && env[4] == 0x00 && env[5] == 0x1b {
			got := env[len(env)-6:]
			if !bytes.Equal(got, mac[:]) {
				t.Fatalf("0x1b AC info = %x, want %x", got, mac)
			}
			return
		}
	}
	t.Fatal("missing 0x1b AC info envelope")
}

func TestConfigStatusAddsConfiguredAPAccount(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.APAccount = func(string) *capwap.PrivApUser {
		var account capwap.PrivApUser
		copy(account.Username[:], "fixture-user")
		copy(account.Password[:], "fixture-password")
		return &account
	}
	e.APConfigTimers = func(APStatus) (uint8, uint32) { return 37, 9 }
	e.RegisterAttachHandlers(fixtureIdentity{})
	s := newSession(&net.UDPAddr{}, e.acData)
	req, _ := capwap.NewParsedPacket(MsgConfigStatus)
	rsp, _ := capwap.NewParsedPacket(6)
	e.reg.handleMsg(&Ctx{Session: s}, MsgConfigStatus, req, rsp)
	if s.EchoInterval != 37 || s.EchoMaxMisses != 5 {
		t.Fatal("AP timeout changed AC miss limit or lost Echo interval", s.EchoInterval, s.EchoMaxMisses)
	}
	timerFound := false
	for _, el := range rsp.Elements {
		if el.Type == 0xc && len(el.Value) == 2 && el.Value[1] == 37 {
			timerFound = true
		}
	}
	if !timerFound {
		t.Fatal("per-AP Echo timer missing from Config Status response")
	}
	found := false
	for _, el := range rsp.Elements {
		if el.Type != 0x25 || len(el.Value) < 6 || el.Value[4] != 0 || el.Value[5] != 0x3d {
			continue
		}
		if len(el.Value) != 138 || !bytes.Contains(el.Value[10:74], []byte("fixture-user")) || !bytes.Contains(el.Value[74:], []byte("fixture-password")) {
			t.Fatal("invalid account element")
		}
		found = true
	}
	if !found {
		t.Fatal("0x3d AP account element missing")
	}
}

func TestJoinACInfoRequiresCapability400(t *testing.T) {
	var mac [6]byte
	find := func(caps []uint32) bool {
		for _, env := range v4JoinEnvelopes(mac, caps) {
			if len(env) >= 6 && env[4] == 0 && env[5] == 0x1b {
				return true
			}
		}
		return false
	}
	if find([]uint32{0}) {
		t.Fatal("0x1b sent without capability 0x400")
	}
	if !find([]uint32{0, 0, 0x400}) {
		t.Fatalf("0x1b missing with capability 0x400: %x", v4JoinEnvelopes(mac, []uint32{0, 0, 0x400}))
	}
}

func TestJoinAdvertisesACCapabilitiesWhenAPSuppliesThem(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterAttachHandlers(fixtureIdentity{})
	s := newSession(&net.UDPAddr{}, e.acData)
	req, _ := capwap.NewParsedPacket(MsgJoin)
	req.Elements = []capwap.Element{{Type: 0x32, Value: make([]byte, 16)}}
	rsp, _ := capwap.NewParsedPacket(capwap.MsgJoinResponse)
	e.reg.handleMsg(&Ctx{Session: s}, MsgJoin, req, rsp)
	for _, el := range rsp.Elements {
		if el.Type == 0x32 && bytes.Equal(el.Value, []byte{0xef, 0x67, 0xff, 0xdf, 0x8f, 0x3a, 0x1e, 0x67, 0x00, 0x0a, 0xbf, 0xee, 0x00, 0x00, 0x00, 0x00}) {
			return
		}
	}
	t.Fatalf("missing 0x32 AC capabilities: %+v", rsp.Elements)
}

func TestConfigStatusBalanceBit(t *testing.T) {
	env := capwap.VendorEnvelopeValue(0x12345678, 0x26,
		[]capwap.PrivElementValue{{Type: 0x26, Value: []byte{0x3f, 0, 0, 0, 0, 0, 0, 0}}})
	setV4BalanceBit(env, false)
	if env[17]&1 != 0 {
		t.Fatalf("balance bit not cleared: %x", env)
	}
	setV4BalanceBit(env, true)
	if env[17]&1 == 0 {
		t.Fatalf("balance bit not set: %x", env)
	}
}

func TestJoinSubCapabilitiesUseSessionWord1Bit26(t *testing.T) {
	for _, tc := range []struct {
		caps []uint32
		want bool
	}{{nil, false}, {[]uint32{1 << 26}, false}, {[]uint32{0, 1 << 26}, true}} {
		e, s, _ := requestTestSession(t)
		e.RegisterAttachHandlers(fixtureIdentity{})
		req, _ := capwap.NewParsedPacket(3)
		if tc.caps != nil {
			var b []byte
			for _, v := range tc.caps {
				b = capwap.AppendUint32BE(b, v)
			}
			req.Elements = []capwap.Element{{Type: 0x32, Value: b}}
		}
		rsp, _ := capwap.NewParsedPacket(4)
		e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
		found := false
		privateElements(rsp, func(typ uint16, b []byte) {
			if typ != 0x8f {
				return
			}
			found = true
			// main@40a2c0 first registers wservice95, portal2, mesh44.
			want := []byte{0, 3, 0, 95, 0, 1, 2, 0, 2, 0, 1, 3, 0, 44, 0, 1, 0x27}
			if !bytes.Equal(b, want) {
				t.Fatalf("subcap registry order/content: %x", b)
			}
		})
		if found != tc.want {
			t.Fatalf("caps%v subcaps%v want%v", tc.caps, found, tc.want)
		}
	}
}

func TestJoinResultPrecedesAllListenerMutations(t *testing.T) {
	r := newRegistry()
	r.Register(3, 1, "early", func(_ *Ctx, _ *capwap.ParsedPacket, rsp *capwap.ParsedPacket) bool {
		if len(rsp.Elements) != 1 || rsp.Elements[0].Type != 0x21 {
			t.Fatal("Join did not pre-add Result before earliest listener")
		}
		setStationResult(rsp, 7)
		return true
	})
	rsp, _ := capwap.NewParsedPacket(4)
	r.handleMsg(&Ctx{}, 3, &capwap.ParsedPacket{}, rsp)
	if binary.BigEndian.Uint32(rsp.Elements[0].Value) != 7 {
		t.Fatal("pre-added Join Result overwrote rejection")
	}
}

func TestEntityCallbacksContinueAfterFailureInPriorityOrder(t *testing.T) {
	r := newRegistry()
	var called []int
	for _, priority := range []uint16{130, 80, 100} {
		priority := priority
		r.RegisterEnt(1, priority, "master-producer", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool {
			called = append(called, int(priority))
			return false
		})
	}
	if !r.fireEnt(1, &Ctx{}) || len(called) != 3 || called[0] != 130 || called[1] != 100 || called[2] != 80 {
		t.Fatal("one callback suppressed later RUN producers", called)
	}
}
