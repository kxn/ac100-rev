package admin

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestMulticastRateCacheMatchesOriginalRadioBuilder(t *testing.T) {
	b, err := os.ReadFile("../../docs/multicast-rate-cache-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Policy    RatePolicy
			Band      int
			Cap43     bool
			Multicast [2]int
			Record    string `json:"native_rate_record"`
			Wire      [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 64 {
		t.Fatal("missing original cache/builder executions", err, len(evidence.Rows))
	}
	for _, row := range evidence.Rows {
		c := cweng.RadioCapability{RadioID: 1, Band: "2.4 GHz", SupportAC: true}
		if row.Band == 1 {
			c.Band = "5 GHz"
		}
		ap := cweng.APStatus{Capabilities: []cweng.RadioCapability{c}}
		if row.Cap43 {
			ap.GeneralCapabilities = []uint32{0, 1 << 11}
		}
		x := &MulticastOptions{Rate2G: row.Multicast[0], Rate5G: row.Multicast[1]}
		p := effectiveRatePolicy(Config{Rates: &row.Policy, Multicast: x}, ap)
		els := radioRateElements(p, ap, c)
		if len(els) != len(row.Wire) {
			t.Fatal("native packet count differs", row, els)
		}
		for i, wire := range row.Wire {
			var typ uint16
			var payload string
			if json.Unmarshal(wire[0], &typ) != nil || json.Unmarshal(wire[1], &payload) != nil {
				t.Fatal("invalid native payload evidence")
			}
			want, _ := hex.DecodeString(payload)
			if binary.BigEndian.Uint16(els[i].Value[6:]) != typ || !bytes.Equal(els[i].Value[10:], want) {
				t.Fatalf("native cap43=%t band=%d cache=%v type=%x\ngot %x\nwant%x", row.Cap43, row.Band, row.Multicast, typ, els[i].Value[10:], want)
			}
		}
		want, _ := hex.DecodeString(row.Record)
		checksum := nativeRateChecksum(p)
		if !bytes.Equal(checksum[:], want) || nativeRateChecksum(p) != nativeRateChecksum(row.Policy) || configurationKey(p, time.Time{}) != configurationKey(row.Policy, time.Time{}) {
			t.Fatal("packet cache changed rate DB checksum or triggered rate-policy replay")
		}
	}
}
