package cweng

import (
	"bytes"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func timeDeadline() time.Time { return time.Now().Add(2 * time.Second) }
func readDeadline() time.Time { return timeDeadline() }

// The .data Config fixture claims 45 bytes for a 41-byte 1e value. Use
// a correctly sized real report, not that malformed fixture as a policy oracle.
func configWithWLANReport(t *testing.T, seq byte, report capwap.PrivWlanList) []byte {
	t.Helper()
	req, err := capwap.ParsePacket(withSeq(t, "cw_cfg_req_0074ef5c.bin", seq))
	if err != nil {
		t.Fatal(err)
	}
	var els []capwap.Element
	for _, el := range req.Elements {
		if el.Type != 0x25 {
			els = append(els, el)
		}
	}
	req.Elements = append(els, vendorElement(0x1e, report.AssembleValue()))
	return req.Assemble()
}
func staleWLANReport() capwap.PrivWlanList {
	ssid := make([]byte, 32)
	copy(ssid, "stale-AP-WLAN")
	return capwap.PrivWlanList{A: 1, B: 1, Entries: []capwap.PrivWlanEntry{{RadioID: 1, SSID: ssid}}}
}

type unusedWserviceProvider struct{}

func (unusedWserviceProvider) WlanServices(APStatus) []WlanService {
	panic("desired WLAN queried during Config reply")
}
func (unusedWserviceProvider) Radios(APStatus) []RadioConfig {
	panic("desired RF queried during Join/Config reply")
}

func TestWserviceHandlers(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.RegisterAttachHandlers(fixtureIdentity{})
	e.RegisterWserviceHandlers(unusedWserviceProvider{})
	go e.Run()
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: e.LocalPort()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	read := func() *capwap.ParsedPacket {
		t.Helper()
		c.SetReadDeadline(readDeadline())
		buf := make([]byte, 65536)
		n, err := c.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		p, err := capwap.ParsePacket(buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	c.Write(withSeq(t, "cw_join_req_0074f150.bin", 2))
	join := read()
	for _, typ := range []uint16{8, 10, 9, 0x63} {
		if privFromEnvelope(t, join, typ) != nil {
			t.Fatalf("Join emitted configuration %x", typ)
		}
	}
	c.Write(configWithWLANReport(t, 3, staleWLANReport()))
	cfg := read()
	for _, typ := range []uint16{8, 10, 9, 0x63} {
		if privFromEnvelope(t, cfg, typ) != nil {
			t.Fatalf("Config reply emitted RUN configuration %x", typ)
		}
	}
	raw := privFromEnvelope(t, cfg, 0x1e)
	report := staleWLANReport()
	report.A = 2
	if !bytes.Equal(raw, report.AssembleValue()) {
		t.Fatalf("wrong legacy WLAN delete response: %x", raw)
	}
}

func TestWserviceConfigOnlyDeletesReportedLegacyWLANs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caps      []uint32
		op        uint32
		hasReport bool
		want      bool
	}{
		{"legacy", nil, 1, true, true}, {"cap4", []uint32{16}, 1, true, false},
		{"cap51", []uint32{0, 1 << 19}, 1, true, false}, {"not-report", nil, 2, true, false}, {"no-report", nil, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := NewEngine(0)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			e.RegisterWserviceHandlers(unusedWserviceProvider{})
			s := newSession(&net.UDPAddr{}, e.acData)
			s.apEntry = &APEntry{GeneralCapabilities: tc.caps}
			req, _ := capwap.NewParsedPacket(5)
			rsp, _ := capwap.NewParsedPacket(6)
			if tc.hasReport {
				report := staleWLANReport()
				report.A = tc.op
				req.Elements = []capwap.Element{vendorElement(0x1e, report.AssembleValue())}
			}
			e.reg.handleMsg(&Ctx{Session: s}, 5, req, rsp)
			if got := privFromEnvelope(t, rsp, 0x1e) != nil; got != tc.want {
				t.Fatal("wrong inventory reply branch", got, tc.want)
			}
		})
	}
}

// privFromEnvelope extracts a private TLV value from the 0x25 envelopes.
func privFromEnvelope(t *testing.T, pkt *capwap.ParsedPacket, privType uint16) []byte {
	t.Helper()
	for _, e := range pkt.Elements {
		if e.Type != 0x0025 || len(e.Value) < 6 {
			continue
		}
		v := e.Value[6:]
		for len(v) >= 4 {
			pt := uint16(v[0])<<8 | uint16(v[1])
			pl := uint16(v[2])<<8 | uint16(v[3])
			if int(pl)+4 > len(v) {
				break
			}
			if pt == privType {
				return v[4 : 4+int(pl)]
			}
			v = v[4+int(pl):]
		}
	}
	return nil
}
