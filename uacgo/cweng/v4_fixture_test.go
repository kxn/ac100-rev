package cweng

import (
	"bytes"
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
		name, req, rsp string
		seq            byte
	}{
		{"discovery", "cw_dis_req_0074f340.bin", "cw_dis_rsp_0074f254.bin", 1},
		{"join", "cw_join_req_0074f150.bin", "cw_join_rsp_0074efe8.bin", 2},
		{"config", "cw_cfg_req_0074ef5c.bin", "cw_cfg_rsp_0074eeb4.bin", 3},
		{"cse", "cw_cse_req_0074ee9c.bin", "cw_cse_rsp_0074ee8c.bin", 4},
	}
	for _, tc := range cases {
		c.Write(withSeq(t, tc.req, tc.seq))
		got := read()
		want := mustFixture(t, tc.rsp)
		if !bytes.Equal(got, want) {
			t.Errorf("%s mismatch\n got %d %x\nwant %d %x", tc.name, len(got), got, len(want), want)
		}
	}
}

func TestV4ConfigStatusSendsEmptyWLANListWhenProviderEmpty(t *testing.T) {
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
	c.Write(withSeq(t, "cw_cfg_req_0074ef5c.bin", 3))
	pkt, err := capwap.ParsePacket(read())
	if err != nil {
		t.Fatal(err)
	}
	v := privFromEnvelope(t, pkt, 0x1e)
	if v == nil {
		t.Fatal("empty WLAN provider must still send 0x1e so APs clear stale WLANs")
	}
	l, err := capwap.ParsePrivWlanList(v)
	if err != nil {
		t.Fatal(err)
	}
	if l.A != 2 || l.B != 0 || len(l.Entries) != 0 {
		t.Fatalf("empty WLAN list = %+v, want A=2 B=0", l)
	}
}

func TestV4JoinACInfoUsesSuppliedMAC(t *testing.T) {
	mac := [6]byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	for _, env := range v4JoinEnvelopes(mac, nil) {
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

func TestConfigStatusAddsConfiguredAPName(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.APDisplayName = func(string) string { return "AP-1" }
	e.RegisterAttachHandlers(fixtureIdentity{})
	s := newSession(&net.UDPAddr{}, e.acData)
	req, _ := capwap.NewParsedPacket(MsgConfigStatus)
	rsp, _ := capwap.NewParsedPacket(6)
	e.reg.handleMsg(&Ctx{Session: s}, MsgConfigStatus, req, rsp)
	found := false
	for _, el := range rsp.Elements {
		if el.Type != 0x25 || len(el.Value) < 6 || el.Value[4] != 0 || el.Value[5] != 0x3d {
			continue
		}
		if !bytes.Contains(el.Value, []byte("AP-1")) {
			t.Fatalf("name missing: %x", el.Value)
		}
		found = true
	}
	if !found {
		t.Fatal("0x3d AP name element missing")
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
		if el.Type == 0x32 && bytes.Equal(el.Value, []byte{0xef, 0x67, 0xff, 0xdf, 0xaf, 0x3a, 0x1e, 0x67, 0x98, 0x0e, 0xbf, 0xee, 0x00, 0x00, 0x00, 0xdc}) {
			return
		}
	}
	t.Fatalf("missing 0x32 AC capabilities: %+v", rsp.Elements)
}

func TestConfigStatusBalanceBit(t *testing.T) {
	env := capwap.VendorEnvelopeValue(0x12345678, 0x26,
		[]capwap.PrivElementValue{{Type: 0x26, Value: []byte{0x3f, 0, 0, 0, 0, 0, 0, 0}}})
	setV4BalanceBit(env, false)
	if env[10]&1 != 0 {
		t.Fatalf("balance bit not cleared: %x", env)
	}
	setV4BalanceBit(env, true)
	if env[10]&1 == 0 {
		t.Fatalf("balance bit not set: %x", env)
	}
}
