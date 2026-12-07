package cweng

import (
	"encoding/binary"
	"encoding/hex"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/internal/legacydtls"
)

func TestDTLSModeRejectsPlainJoin(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.legacyDTLS = &legacydtls.Server{}
	e.RegisterAttachHandlers(fixtureIdentity{})
	e.handleDatagram(withSeq(t, "cw_join_req_0074f150.bin", 2), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12000})
	if len(e.APs()) != 0 {
		t.Fatal("plaintext join bypassed DTLS")
	}
	if err := e.sendTo(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12000}, synthMsg(t, 7, 1)); err == nil {
		t.Fatal("command fell back to plaintext without an authenticated session")
	}
}

func TestRadioObservationFromVendorEvent(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	s := newSession(&net.UDPAddr{}, e.acData)
	// Independent decrypted V6 frame 124: radio 2, mode 13, ch40, power27.
	b, _ := hex.DecodeString("12345678000000250005020d28001b")
	req, _ := capwap.NewParsedPacket(9)
	rsp, _ := capwap.NewParsedPacket(10)
	req.Elements = []capwap.Element{{Type: 0x25, Value: b}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	r := s.radioStatus[2]
	if r.Channel != 40 || r.Mode != 13 || r.Power != 27 || r.Seen.IsZero() {
		t.Fatalf("observation %+v", r)
	}
}

func TestClientRoamIgnoresOldAPDisconnect(t *testing.T) {
	table := NewClientTable()
	mac := [6]byte{2, 3, 4, 5, 6, 7}
	table.StationEvent(ClientEvent{Kind: "associate", State: "connected", MAC: mac, APID: "ap-a", RadioID: 1, WLANID: 1})
	table.StationEvent(ClientEvent{Kind: "associate", State: "connected", MAC: mac, APID: "ap-b", RadioID: 2, WLANID: 1})
	table.StationEvent(ClientEvent{Kind: "disassociate", State: "disconnected", MAC: mac, APID: "ap-a", RadioID: 1, WLANID: 1})
	v := table.All()[0]
	if v.APID != "ap-b" || v.State != "connected" {
		t.Fatalf("stale disconnect replaced new association %+v", v)
	}
	rssi := int8(-57)
	table.StationEvent(ClientEvent{Kind: "statistics", MAC: mac, APID: "ap-b", RadioID: 2, WLANID: 1, RSSI: &rssi, Seen: time.Now()})
	v = table.All()[0]
	if v.State != "connected" || v.RSSI == nil || *v.RSSI != -57 {
		t.Fatalf("statistics erased association %+v", v)
	}
	table.StationEvent(ClientEvent{Kind: "disassociate", State: "disconnected", MAC: mac, APID: "ap-b", RadioID: 2, WLANID: 1})
	if table.All()[0].State != "disconnected" {
		t.Fatal("disconnect not reflected")
	}
}

func TestNewStationAssociationResponse(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	s := newSession(&net.UDPAddr{}, e.acData)
	// 0x8a literal, radio2/WLAN1, metadata1, phase1, sub0 backfill aabb.
	b, _ := hex.DecodeString("020102030405060700000001010000000600000002aabb")
	req, _ := capwap.NewParsedPacket(9)
	rsp, _ := capwap.NewParsedPacket(10)
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0, []capwap.PrivElementValue{{Type: 0x8a, Value: b}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	var got []byte
	privateElements(rsp, func(typ uint16, b []byte) {
		if typ == 0x8b {
			got = b
		}
	})
	// Response copies radio/WLAN/MAC/phase, result0, maps request sub0 to result sub1.
	want, _ := hex.DecodeString("020102030405060700000000010000000600010002aabb")
	if string(got) != string(want) {
		t.Fatalf("response %x want %x", got, want)
	}
	rows := table.All()
	if len(rows) != 1 || rows[0].WLANID != 1 || rows[0].State != "connected" {
		t.Fatalf("station state %+v", rows)
	}
}

func TestLegacyAssociationPermitEchoesPhysicalBackfill(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	s := newSession(&net.UDPAddr{}, e.acData)
	b, _ := hex.DecodeString("0201020304050607ffffffec000000020000")
	req, _ := capwap.NewParsedPacket(9)
	rsp, _ := capwap.NewParsedPacket(10)
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 2, []capwap.PrivElementValue{{Type: 2, Value: b}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	var result []byte
	privateElements(rsp, func(typ uint16, b []byte) {
		if typ == 4 {
			result = b
		}
	})
	want, _ := hex.DecodeString("020102030405060700000000000000020000")
	if hex.EncodeToString(result) != hex.EncodeToString(want) {
		t.Fatalf("missing permit %x", result)
	}
	if v := table.All(); len(v) != 1 || v[0].State != "connected" || v[0].RSSI == nil || *v[0].RSSI != -20 {
		t.Fatal(v)
	}
}

func TestClientConfirmedByAPAddressAndStatisticsReports(t *testing.T) {
	for _, kind := range []string{"ip", "statistics"} {
		table := NewClientTable()
		mac := [6]byte{2, 3, 4, 5, 6, 7}
		table.StationEvent(ClientEvent{Kind: "associate", State: "associating", MAC: mac, APID: "ap", RadioID: 2, WLANID: 1})
		ev := ClientEvent{Kind: kind, MAC: mac, APID: "ap", RadioID: 2, WLANID: 1, IP: "192.0.2.2"}
		if kind == "statistics" {
			ev.Statistics = &ClientStatistics{NegotiatedMbps: 1201}
		}
		table.StationEvent(ev)
		if table.All()[0].State != "connected" {
			t.Fatalf("AP %s report did not confirm connection", kind)
		}
	}
}

func TestClientIPv6ReportPreservesIPv4(t *testing.T) {
	table := NewClientTable()
	mac := [6]byte{2, 3, 4, 5, 6, 7}
	table.StationEvent(ClientEvent{Kind: "associate", State: "associating", APID: "ap", RadioID: 1, WLANID: 1, MAC: mac})
	for _, ip := range []string{"192.0.2.2", "fe80::1234", "2001:db8::1", "fe80::1234"} {
		table.StationEvent(ClientEvent{Kind: "ip", APID: "ap", MAC: mac, IP: ip})
	}
	v := table.All()[0]
	if v.IP != "192.0.2.2" || len(v.IPv6) != 2 || v.State != "connected" {
		t.Fatal(v)
	}
	v.IPv6[0] = "modified"
	if table.All()[0].IPv6[0] == "modified" {
		t.Fatal("snapshot exposes mutable address list")
	}
}

func TestUnknownStationStatisticsCannotInventAssociation(t *testing.T) {
	table := NewClientTable()
	mac := [6]byte{2, 3, 4, 5, 6, 7}
	table.StationEvent(ClientEvent{Kind: "ip", APID: "ap", MAC: mac, IP: "192.0.2.2"})
	table.StationEvent(ClientEvent{Kind: "statistics", APID: "ap", MAC: mac, RadioID: 2, WLANID: 1, Statistics: &ClientStatistics{NegotiatedMbps: 1201}})
	if len(table.All()) != 0 {
		t.Fatal("statistics/IP created wireless membership")
	}
}

func TestPrivateElementsToleratesOversizedPMKLength(t *testing.T) {
	pm := capwap.PrivStaPMKReq{Operation: 0, Result: 0, Radio: 2, WLAN: 2}
	pm.MAC = [6]byte{0xfc, 0xab, 0xd0, 0xb3, 0xc5, 0xb3}
	data := pm.AssembleValue()
	if len(data) != 101 {
		t.Fatalf("PMK size %d", len(data))
	}
	v := capwap.VendorEnvelopeValue(0x12345678, 0, []capwap.PrivElementValue{{Type: 0x49, Value: data}})
	// 3007 V4 advertises 108 while carrying the 101-byte V4 struct.
	binary.BigEndian.PutUint16(v[8:], 108)
	p := &capwap.ParsedPacket{Elements: []capwap.Element{{Type: 0x25, Value: v}}}
	var got []byte
	privateElements(p, func(typ uint16, b []byte) {
		if typ == 0x49 {
			got = b
		}
	})
	if len(got) != 101 {
		t.Fatalf("0x49 data len %d, want 101", len(got))
	}
	parsed, err := capwap.ParsePrivStaPMKReq(got)
	if err != nil || parsed.Radio != 2 || parsed.MAC != pm.MAC {
		t.Fatalf("parsed %+v err %v", parsed, err)
	}
}

func TestStationEventPacketSkipsResultCode0x21(t *testing.T) {
	mk := func(elems ...capwap.Element) *capwap.ParsedPacket {
		p, _ := capwap.NewParsedPacket(9)
		p.Elements = elems
		return p
	}
	p := mk(
		capwap.Element{Type: 0x21, Value: []byte{0, 0, 0, 0}},
		capwap.Element{Type: 0x33, Value: []byte{2, 0, 0, 0, 0}},
	)
	got := stationEventPacket(p)
	if len(got.Elements) != 1 || got.Elements[0].Type != 0x33 {
		t.Fatalf("result code 0x21 shadowed 0x33: %#v", got.Elements)
	}
}

func TestNewAssociationMapsMLOSubToOneAndEmptyTypeTwo(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterWstaHandlers(NewClientTable())
	s := newSession(&net.UDPAddr{}, e.acData)
	// sub0 backfill aabb, sub1 empty MLO marker.
	b, _ := hex.DecodeString("020102030405060700000001010000000a00000002aabb00010000")
	req, _ := capwap.NewParsedPacket(9)
	rsp, _ := capwap.NewParsedPacket(10)
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0, []capwap.PrivElementValue{{Type: 0x8a, Value: b}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	var got []byte
	privateElements(rsp, func(typ uint16, b []byte) {
		if typ == 0x8b {
			got = b
		}
	})
	want, _ := hex.DecodeString("020102030405060700000000010000000a00010002aabb00020000")
	if string(got) != string(want) {
		t.Fatalf("response %x want %x", got, want)
	}
}

func TestLegacyAssociationUsesCapabilityForPositiveRSSI(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{RadioCount: 2, GeneralCapabilities: []uint32{1 << 6}}
	b, _ := hex.DecodeString("01010203040506070000000a00000000")
	req, _ := capwap.NewParsedPacket(9)
	rsp, _ := capwap.NewParsedPacket(10)
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 2, []capwap.PrivElementValue{{Type: 2, Value: b}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	rows := table.All()
	if len(rows) != 1 || rows[0].RSSI == nil || *rows[0].RSSI != 10 {
		t.Fatalf("positive RSSI not preserved: %+v", rows)
	}
}

func TestMLOSuccessAddsServiceVLANSubelement(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	table := NewClientTable()
	table.ResolveServiceVLAN = func(string, uint8, uint32) (uint16, bool) { return 100, true }
	e.RegisterWstaHandlers(table)
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{RadioCount: 2, SubCapabilities: map[uint16]uint32{0x5f: 2}}
	root := [6]byte{2, 0, 0, 0, 0, 1}
	link := [6]byte{2, 0, 0, 0, 0, 2}
	mlo := append([]byte{}, root[:]...)
	mlo = append(mlo, 1, 2, 1)
	mlo = append(mlo, link[:]...)
	mlo = append(mlo, 0, 0, 0, 0)
	a := capwap.StaAssociationNew{Radio: 2, WLAN: 1, MAC: root, Phase: 1, Sub: []capwap.Element{{Type: 1, Value: mlo}}}
	req, _ := capwap.NewParsedPacket(9)
	rsp, _ := capwap.NewParsedPacket(10)
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0, []capwap.PrivElementValue{{Type: 0x8a, Value: a.AssembleValue()}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	var got []byte
	privateElements(rsp, func(typ uint16, b []byte) {
		if typ == 0x8b {
			got = b
		}
	})
	v, err := capwap.ParseStaAssociationNew(got)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sub) == 0 || v.Sub[0].Type != 0 || len(v.Sub[0].Value) != 2 || capwap.Uint16BE(v.Sub[0].Value) != 100 {
		t.Fatalf("mlo subelements %#v", v.Sub)
	}
}

func TestV4AuditMultiLinkAndTimeDriftHandlers(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{GeneralCapabilities: []uint32{0x10, 0x00080000}}
	env := func(typ uint16, v []byte) []capwap.Element {
		return []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0, []capwap.PrivElementValue{{Type: typ, Value: v}})}}
	}
	var gotSniff bool
	e.OnSniffingStats = func(string, time.Time, capwap.PrvSniffingStatistics) { gotSniff = true }
	row := make([]byte, 14)
	row[1] = 36
	sniff := append([]byte{0, 0, 0, 1}, row...)
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = env(0x6e, sniff)
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, &capwap.ParsedPacket{})
	if !gotSniff {
		t.Fatal("0x6e did not reach OnSniffingStats")
	}

	var gotLink uint32
	e.OnMultiLink = func(_ string, _ time.Time, link *uint32, _ *[16]byte) {
		if link != nil {
			gotLink = *link
		}
	}
	req, _ = capwap.NewParsedPacket(9)
	req.Elements = env(0x40, []byte{0, 0, 0, 1})
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, &capwap.ParsedPacket{})
	if gotLink != 1 {
		t.Fatalf("0x40 link = %d", gotLink)
	}

	var gotSkew uint32
	e.OnAPTimeDrift = func(_ string, _ time.Time, _ capwap.PrivTimeSync, skew uint32) { gotSkew = skew }
	apTime := uint32(time.Now().Unix() - 100)
	b := []byte{byte(apTime >> 24), byte(apTime >> 16), byte(apTime >> 8), byte(apTime), 0, 0, 0, 10}
	req, _ = capwap.NewParsedPacket(13)
	req.Elements = env(0x8d, b)
	e.reg.handleMsg(&Ctx{Session: s}, 13, req, &capwap.ParsedPacket{})
	if gotSkew < 90 || gotSkew > 110 {
		t.Fatalf("0x8d skew = %d", gotSkew)
	}

	var gotPass string
	e.OnPassthrough = func(_ string, _ time.Time, info capwap.PrivPassthrough) {
		gotPass = string(info.Data)
	}
	req, _ = capwap.NewParsedPacket(9)
	req.Elements = env(0xa5, []byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 3, 'a', 'b', 'c'})
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, &capwap.ParsedPacket{})
	if gotPass != "abc" {
		t.Fatalf("0xa5 data = %q", gotPass)
	}
}

func TestMultiLinkResultHookAddsStatusEnvelope(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	e.MultiLinkResult = func(ap string, link *uint32, sum *[16]byte) (uint32, bool) {
		if link == nil || *link != 1 {
			t.Fatalf("link = %v", link)
		}
		return 3, true
	}
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{GeneralCapabilities: []uint32{0x10, 0x00080000}}
	req, _ := capwap.NewParsedPacket(capwap.MsgWTPEvent)
	req.Elements = []capwap.Element{{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 0x40,
		[]capwap.PrivElementValue{{Type: 0x40, Value: []byte{0, 0, 0, 1}}})}}
	rsp, _ := capwap.NewParsedPacket(10)
	e.reg.handleMsg(&Ctx{Session: s}, capwap.MsgWTPEvent, req, rsp)
	if !s.multiLinkSet || s.multiLink != 1 {
		t.Fatalf("multi-link state not stored: set=%v link=%d", s.multiLinkSet, s.multiLink)
	}
	for _, el := range rsp.Elements {
		if el.Type == 0x0025 && len(el.Value) == 14 && el.Value[4] == 0 && el.Value[5] == 0x40 &&
			el.Value[6] == 0 && el.Value[7] == 0x40 && el.Value[10] == 0 && el.Value[13] == 3 {
			return
		}
	}
	t.Fatalf("missing multi-link 0x40 result: %+v", rsp.Elements)
}

func TestMultiLinkDefaultStatusReply(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{GeneralCapabilities: []uint32{0x10, 0x00080000}}
	handle := func(link uint32) uint32 {
		req, _ := capwap.NewParsedPacket(capwap.MsgWTPEvent)
		req.Elements = []capwap.Element{{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 0x40,
			[]capwap.PrivElementValue{{Type: 0x40, Value: []byte{0, 0, 0, byte(link)}}})}}
		rsp, _ := capwap.NewParsedPacket(10)
		e.reg.handleMsg(&Ctx{Session: s}, capwap.MsgWTPEvent, req, rsp)
		for _, el := range rsp.Elements {
			if el.Type == 0x0025 && len(el.Value) == 14 && el.Value[4] == 0 && el.Value[5] == 0x40 &&
				el.Value[6] == 0 && el.Value[7] == 0x40 {
				return uint32(el.Value[10])<<24 | uint32(el.Value[11])<<16 | uint32(el.Value[12])<<8 | uint32(el.Value[13])
			}
		}
		t.Fatalf("missing 0x40 reply for link %d: %+v", link, rsp.Elements)
		return 0
	}
	if got := handle(0); got != 2 {
		t.Fatalf("initial standby = %d, want 2", got)
	}
	if got := handle(1); got != 4 {
		t.Fatalf("switch to master after standby reply = %d, want 4", got)
	}
	if got := handle(1); got != 2 {
		t.Fatalf("unchanged master = %d, want 2", got)
	}
	if got := handle(0); got != 2 {
		t.Fatalf("switch back to standby = %d, want 2", got)
	}
}

func TestMultiLinkChecksumReportsChange(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{GeneralCapabilities: []uint32{0, 0x00080000}}
	handle := func(sum byte) byte {
		req, _ := capwap.NewParsedPacket(capwap.MsgWTPEvent)
		req.Elements = []capwap.Element{{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 0x41,
			[]capwap.PrivElementValue{{Type: 0x41, Value: append([]byte{sum}, make([]byte, 15)...)}})}}
		rsp, _ := capwap.NewParsedPacket(10)
		e.reg.handleMsg(&Ctx{Session: s}, capwap.MsgWTPEvent, req, rsp)
		for _, el := range rsp.Elements {
			if el.Type == 0x0025 && len(el.Value) == 11 && el.Value[4] == 0 && el.Value[5] == 0x85 {
				return el.Value[10]
			}
		}
		t.Fatalf("missing 0x85 reply: %+v", rsp.Elements)
		return 0
	}
	if got := handle(1); got != 1 {
		t.Fatalf("first checksum changed = %d, want 1", got)
	}
	if got := handle(1); got != 1 {
		t.Fatalf("repeated stale checksum became valid: %d", got)
	}
	if err := e.noteConfigChecksum(sessionID(s), [16]byte{1}); err != nil {
		t.Fatal(err)
	}
	if got := handle(1); got != 0 {
		t.Fatalf("controller checksum did not match: %d", got)
	}
	if got := handle(2); got != 1 {
		t.Fatalf("new checksum changed = %d, want 1", got)
	}
}

func TestMultiLinkMasterSwitchUsesPendingChecksumChange(t *testing.T) {
	s := &Session{}
	s.multiLink, s.multiLinkSet = 0, true
	s.multiLinkChecksumChanged([16]byte{1})
	master := uint32(1)
	if code, ok := s.evalMultiLink(&master, nil); !ok || code != 4 {
		t.Fatalf("switch to master with pending checksum change = %d/%v, want 4/true", code, ok)
	}
	// A repeated master value is unchanged and always returns2, independent
	// of the retained changed flag (which the original sets again at exit).
	if code, ok := s.evalMultiLink(&master, nil); !ok || code != 2 {
		t.Fatalf("repeat master switch = %d/%v, want 2/true", code, ok)
	}
}

func TestMultiLinkRequiresAPCapability(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{}
	req, _ := capwap.NewParsedPacket(capwap.MsgWTPEvent)
	req.Elements = []capwap.Element{{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 0x40,
		[]capwap.PrivElementValue{{Type: 0x40, Value: []byte{0, 0, 0, 1}}})}}
	rsp, _ := capwap.NewParsedPacket(10)
	e.reg.handleMsg(&Ctx{Session: s}, capwap.MsgWTPEvent, req, rsp)
	if len(rsp.Elements) != 0 || s.multiLinkSet {
		t.Fatalf("multi-link replied without AP capability bits: %+v set=%v", rsp.Elements, s.multiLinkSet)
	}
}

func TestMultiLinkChangedPersistsPerAP(t *testing.T) {
	e := &Engine{}
	if e.multiLinkChanged("aa:bb:cc:dd:ee:01") {
		t.Fatal("fresh engine reported a change")
	}
	e.setMultiLinkChanged("aa:bb:cc:dd:ee:01", true)
	if !e.multiLinkChanged("aa:bb:cc:dd:ee:01") {
		t.Fatal("change was not stored")
	}
	if e.multiLinkChanged("aa:bb:cc:dd:ee:02") {
		t.Fatal("change leaked to another AP")
	}
	e.setMultiLinkChanged("aa:bb:cc:dd:ee:01", false)
	if e.multiLinkChanged("aa:bb:cc:dd:ee:01") {
		t.Fatal("change was not cleared")
	}
}

func TestRadioObservationUsesFirstRecordAndNormalizesUnavailableChannel(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterObservationHandlers()
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{RadioCount: 2, Capabilities: []RadioCapability{{RadioID: 1, MaxPower: 30}, {RadioID: 2, MaxPower: 30}}}
	observe := func(rows ...[]byte) {
		req, _ := capwap.NewParsedPacket(9)
		for _, row := range rows {
			req.Elements = append(req.Elements, capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x25, []capwap.PrivElementValue{{Type: 0x25, Value: row}})})
		}
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, nil)
	}
	observe([]byte{1, 13, 255, 0, 20}, []byte{2, 13, 36, 0, 20})
	if row, ok := s.radioStatus[1]; !ok || row.Channel != 0 || len(s.radioStatus) != 1 {
		t.Fatalf("first-record semantics or unavailable sentinel lost: %+v", s.radioStatus)
	}
	// An invalid first record must not fall through to a second valid one.
	observe([]byte{1, 14, 11, 0, 20}, []byte{1, 13, 6, 0, 20})
	observe([]byte{3, 13, 36, 0, 20})
	if s.radioStatus[1].Channel != 0 || len(s.radioStatus) != 1 {
		t.Fatalf("invalid driver report mutated radio state: %+v", s.radioStatus)
	}
}
