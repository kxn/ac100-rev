package cweng

import (
	"net"
	"testing"
	"time"

	"uacgo/capwap"
)

func TestStationDeassocPrivate3MarksDisconnected(t *testing.T) {
	e, err := NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	table := NewClientTable()
	e.RegisterWstaHandlers(table)
	s := newSession(&net.UDPAddr{}, e.acData)
	s.apEntry = &APEntry{RadioCount: 2}
	mac := [6]byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	table.StationEvent(ClientEvent{Kind: "associate", State: "connected", MAC: mac, APID: sessionID(s), RadioID: 2, WLANID: 1, Seen: time.Now()})

	req, _ := capwap.NewParsedPacket(capwap.MsgWTPEvent)
	rsp, _ := capwap.NewParsedPacket(capwap.MsgWTPEventResponse)
	wire := []byte{2, 1, mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]}
	req.Elements = []capwap.Element{{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 3, []capwap.PrivElementValue{{Type: 3, Value: wire}})}}
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	all := table.All()
	if len(all) != 1 || all[0].State != "disconnected" {
		t.Fatalf("clients = %+v", all)
	}
}
