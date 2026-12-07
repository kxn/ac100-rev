package cweng

import (
	"context"
	"errors"
	"testing"
	"time"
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

func TestJoinReportedZeroRetriesDoesNotUseProfileDefault(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.GeneralCapabilities[0] |= 1 << 11
	e.RegisterAttachHandlers(fixtureIdentity{})
	req, _ := capwap.NewParsedPacket(3)
	req.Elements = []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x86, []capwap.PrivElementValue{{Type: 0x86, Value: capwap.PrivRetransmit{Interval: 1}.AssembleValue()}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, &capwap.ParsedPacket{})
	s.RetransInterval = 10
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ticket.Wait(ctx); err == nil {
		t.Fatal("missing response succeeded")
	}
	if len(sent) != 1 {
		t.Fatalf("AP requested zero retransmits, sent %d times", len(sent))
	}
}

func TestAPConstantRetransmitModeDoesNotBackOff(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.GeneralCapabilities[0] |= 1 << 11
	s.RetransMode, s.RetransMax, s.RetransInterval = 1, 2, 150
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Three 150ms intervals finish in 450ms. Incorrect exponential
	// backoff takes 1050ms and loses to the caller's 1s deadline.
	if _, err := ticket.Wait(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("constant-mode timeout: %v", err)
	}
	if len(sent) != 3 {
		t.Fatalf("constant-mode sends=%d", len(sent))
	}
}
