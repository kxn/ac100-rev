package cweng

import (
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"testing"
	"uacgo/capwap"
)

func TestJoinACChecksumFeatureMatchesOriginalAPCommitDispatch(t *testing.T) {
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
	var words []byte
	for _, el := range rsp.Elements {
		if el.Type == 0x32 {
			words = el.Value
		}
	}
	if len(words) != 16 {
		t.Fatal("missing actual AC capability response")
	}
	deferred := binary.BigEndian.Uint32(words[4:])&(1<<19) != 0
	b, err := os.ReadFile("../../docs/ap-checksum-commit-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Kind          string
			Support, Same bool
			Failure       bool    `json:"timer_failure"`
			Short         [][]int `json:"short_timers"`
			Mapd          [][]int `json:"mapd_timers"`
			Trace         [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 33 {
		t.Fatal("missing AP commit instructions", err)
	}
	matched := 0
	for _, row := range evidence.Rows {
		if row.Kind != "private41" || row.Support != deferred || row.Same || row.Failure {
			continue
		}
		matched++
		if len(row.Short) != 1 || row.Short[0][0] > 333 || len(row.Mapd) != 0 || len(row.Trace) == 0 {
			t.Fatal("AC-advertised feature selected the legacy ten-second path", row)
		}
	}
	if !deferred || matched != 3 {
		t.Fatal("reference AC checksum support is absent or untested", deferred, matched)
	}
}
