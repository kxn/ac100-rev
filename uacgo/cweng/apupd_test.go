package cweng

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestUpdImageHandshakeAndACPushMatchesV6(t *testing.T) {
	e, _ := NewEngine(0)
	defer e.Close()
	e.RegisterAttachHandlers(fixtureIdentity{})
	identifier := append([]byte{0x12, 0x34, 0x56, 0x78}, make([]byte, 14)...)
	identifier[5] = 1
	e.RegisterUpdHandlers(func(ap string, connection time.Time, id []byte) (capwap.ImageInformation, error) {
		if ap == "" || connection.IsZero() || !bytes.Equal(id, identifier) {
			return capwap.ImageInformation{}, fmt.Errorf("not scheduled")
		}
		return capwap.ImageInformation{FileInfo: 2000, Info: [16]byte{1, 2, 3}}, nil
	})
	go e.Run()
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: e.LocalPort()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	read := func() *capwap.ParsedPacket {
		b := make([]byte, 65536)
		c.SetReadDeadline(time.Now().Add(time.Second))
		n, err := c.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		p, err := capwap.ParsePacket(b[:n])
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for i, name := range []string{"cw_join_req_0074f150.bin", "cw_cfg_req_0074ef5c.bin", "cw_cse_req_0074ee9c.bin"} {
		c.Write(withSeq(t, name, byte(i+2)))
		read()
	}
	// An invented offset pull must be rejected, never expose a global firmware.
	p, _ := capwap.NewParsedPacket(15)
	p.Control.SeqNum = 5
	p.Elements = []capwap.Element{{Type: 0x18, Value: []byte{5, 0, 4, 0, 0, 4, 0}}}
	c.Write(p.Assemble())
	rsp := read()
	rc, _ := elementOf(rsp, 0x21)
	if !bytes.Equal(rc.Value, []byte{0, 0, 0, 0x10}) {
		t.Fatal("unsolicited download accepted")
	}
	p.Control.SeqNum = 6
	p.Elements = []capwap.Element{{Type: 0x19, Value: identifier}, {Type: 0x1b, Value: []byte{}}}
	c.Write(p.Assemble())
	rsp = read()
	info, ok := elementOf(rsp, 0x1a)
	if !ok || !bytes.Equal(info.Value[:4], []byte{0, 0, 7, 208}) || len(info.Value) != 20 {
		t.Fatal(info)
	}
	ap := e.APs()[0]
	done := make(chan error, 1)
	chunk := []byte{1, 0xaa, 0xbb, 0xcc}
	go func() {
		_, err := e.Request(PinAP(context.Background(), ap), ap.ID, 15, []capwap.Element{{Type: 0x18, Value: chunk}})
		done <- err
	}()
	command := read()
	if command.Control.MsgType != 15 || !bytes.Equal(command.Elements[0].Value, chunk) {
		t.Fatal("push chunk wire differs", command)
	}
	ack, _ := capwap.NewParsedPacket(16)
	ack.Control.SeqNum = command.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	c.Write(ack.Assemble())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestImageActionsAcceptConfigAndImageResponses(t *testing.T) {
	e, _ := NewEngine(0)
	defer e.Close()
	calls := 0
	e.RegisterImageActions(ImageHooks{Action: func(ap string, connection time.Time, a capwap.PrivSubFirmwareAction) (*capwap.PrivSubFirmwareAction, error) {
		calls++
		return nil, nil
	}})
	action := capwap.PrivSubFirmwareAction{Type: 1, SubType: 0, Action: 0}
	req := &capwap.ParsedPacket{Elements: []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0xb1, []capwap.PrivElementValue{{Type: 0xb1, Value: action.AssembleValue()}})}}}
	ctx := &Ctx{Session: &Session{}}
	e.reg.handleMsg(ctx, capwap.MsgConfigurationUpdateResponse, req, nil)
	e.reg.handleMsg(ctx, capwap.MsgImageDataResponse, req, nil)
	if calls != 2 {
		t.Fatalf("image actions handled %d times, want 2", calls)
	}
}

func TestImageResponseDispatchOrderAndNoResultCode(t *testing.T) {
	e, _ := NewEngine(0)
	defer e.Close()
	var large, sub, actions int
	var gotResult, gotCode uint32
	e.RegisterImageActions(ImageHooks{
		Action: func(string, time.Time, capwap.PrivSubFirmwareAction) (*capwap.PrivSubFirmwareAction, error) {
			actions++
			return nil, nil
		},
		LargeInfo: func(_ string, _ time.Time, i capwap.PrivLargeFirmwareInfo) error {
			large++
			if i.TotalSize != 4096 || i.SubImages != 1 {
				t.Fatalf("large info %+v", i)
			}
			return nil
		},
		SubImageInfo: func(_ string, _ time.Time, i capwap.PrivSubFirmwareInfo) error {
			sub++
			if i.SubType != 2 || i.TotalSize != 1024 {
				t.Fatalf("sub info %+v", i)
			}
			return nil
		},
		Result: func(_ string, _ time.Time, result, code uint32) { gotResult, gotCode = result, code },
	})
	ctx := &Ctx{Session: &Session{}}
	action := capwap.PrivSubFirmwareAction{Type: 3, SubType: 255, Action: 0}
	largeInfo := capwap.PrivLargeFirmwareInfo{Type: 0, TotalSize: 4096, SubImages: 1}
	subInfo := capwap.PrivSubFirmwareInfo{Type: 0, SubType: 2, TotalSize: 1024}
	wrap := func(t uint16, v []byte) capwap.Element {
		return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, t, []capwap.PrivElementValue{{Type: t, Value: v}})}
	}
	msg8 := &capwap.ParsedPacket{Elements: []capwap.Element{wrap(0xaf, largeInfo.AssembleValue()), wrap(0xb1, action.AssembleValue())}}
	e.reg.handleMsg(ctx, capwap.MsgConfigurationUpdateResponse, msg8, nil)
	if large != 1 || actions != 1 {
		t.Fatalf("msg8 large=%d actions=%d", large, actions)
	}
	msg16sub := &capwap.ParsedPacket{Elements: []capwap.Element{wrap(0xb0, subInfo.AssembleValue()), wrap(0xb1, action.AssembleValue())}}
	e.reg.handleMsg(ctx, capwap.MsgImageDataResponse, msg16sub, nil)
	if sub != 1 || actions != 1 {
		t.Fatalf("msg16 sub=%d actions=%d", sub, actions)
	}
	msg16result := &capwap.ParsedPacket{Elements: []capwap.Element{wrap(0x1c, []byte{0, 0, 0, 7}), {Type: 0x21, Value: []byte{0, 0, 0, 0}}}}
	e.reg.handleMsg(ctx, capwap.MsgImageDataResponse, msg16result, nil)
	if gotResult != 7 || gotCode != 0 {
		t.Fatalf("result %d code %d", gotResult, gotCode)
	}
	rsp := &capwap.ParsedPacket{}
	e.reg.handleMsg(ctx, capwap.MsgImageDataRequest, &capwap.ParsedPacket{Elements: []capwap.Element{wrap(0xb1, action.AssembleValue())}}, rsp)
	for _, el := range rsp.Elements {
		if el.Type == 0x21 {
			t.Fatal("0xb1 action path must not add a result code")
		}
	}
}
