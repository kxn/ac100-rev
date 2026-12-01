package cweng

import (
	"testing"
	"uacgo/capwap"
)

func TestJoinRetransmitParametersApplied(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.RegisterAttachHandlers(fixtureIdentity{})
	req, _ := capwap.NewParsedPacket(3)
	p := capwap.PrivRetransmit{MaxRetries: 7, Interval: 9, Mode: 1}
	req.Elements = []capwap.Element{{
		Type: 0x0025,
		Value: capwap.VendorEnvelopeValue(0x12345678, 0x86,
			[]capwap.PrivElementValue{{Type: 0x86, Value: p.AssembleValue()}}),
	}}
	rsp, _ := capwap.NewParsedPacket(4)
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	if s.RetransMax != 7 || s.RetransInterval != 9000 || s.RetransMode != 1 {
		t.Fatalf("retransmit params = max %d interval %d mode %d", s.RetransMax, s.RetransInterval, s.RetransMode)
	}
}
