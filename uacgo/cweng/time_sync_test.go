package cweng

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestTimeSyncJSONMethodAndSecond(t *testing.T) {
	now := time.Unix(1764561233, 0)
	var v struct {
		Method string `json:"method"`
		System struct {
			SetTime struct {
				Date string `json:"date"`
				Time string `json:"time"`
			} `json:"set_time"`
		} `json:"system"`
	}
	if err := json.Unmarshal(timeSyncJSON(now), &v); err != nil {
		t.Fatal(err)
	}
	want := now.Add(time.Second)
	if v.Method != "do" || v.System.SetTime.Date != want.Format("2006/01/02") || v.System.SetTime.Time != "1764561234" {
		t.Fatalf("body = %+v", v)
	}
}

func TestTimeSyncHandlerSendsTDCPPacketWithoutBlocking(t *testing.T) {
	e, s, sent := requestTestSession(t)
	e.RegisterObservationHandlers()
	apTime := uint32(time.Now().Add(-time.Hour).Unix())
	v := binary.BigEndian.AppendUint32(nil, apTime)
	v = binary.BigEndian.AppendUint32(v, 1)
	req, _ := capwap.NewParsedPacket(13)
	req.Elements = []capwap.Element{{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 0x8d,
		[]capwap.PrivElementValue{{Type: 0x8d, Value: v}})}}
	done := make(chan struct{})
	go func() {
		e.reg.handleMsg(&Ctx{Session: s}, 13, req, nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("0x8d handler blocked")
	}
	select {
	case p := <-sent:
		if p.Control.MsgType != 7 {
			t.Fatalf("sent message type %d, want 7", p.Control.MsgType)
		}
		found := false
		for _, el := range p.Elements {
			if el.Type == 0x0025 && bytes.Contains(el.Value, []byte(`"method":"do"`)) {
				found = true
			}
		}
		if !found {
			t.Fatal("TDCP JSON not sent")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no TDCP packet sent")
	}
}
