package admin

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"uacgo/cweng"
)

func TestRadioAdvancedWireMatchesOriginalAPIndirectCacheExecution(t *testing.T) {
	b, err := os.ReadFile("../../docs/ap-radio-cache-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Mode, Width int
			RSSI        bool `json:"ac_rssi"`
			Special     bool `json:"ac_special"`
			Wire        string
			APMode      int    `json:"ap_mode"`
			APWidth     int    `json:"ap_width"`
			Cache       string `json:"radio_cache_after"`
			Trace       [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 288 {
		t.Fatal("missing AP instruction evidence", err)
	}
	for _, row := range evidence.Rows {
		cap := cweng.RadioCapability{RadioID: 1, Band: "2.4 GHz", MaxClients: 64}
		ap := cweng.APStatus{GeneralCapabilities: []uint32{0}}
		if row.RSSI {
			ap.GeneralCapabilities[0] |= 1 << 1
		}
		if row.Special {
			ap.GeneralCapabilities[0] |= 1 << 25
		}
		a := defaultRadioAdvanced(cap)
		a.Mode, a.Bandwidth, a.MaxClients, a.WMM, a.ShortGI, a.BroadcastProbe = row.Mode, row.Width, 64, true, true, false
		a.RSSIRestrict, a.RSSIThreshold, a.RSSIKick, a.RSSIKickThreshold = true, -75, true, -85
		var wire []byte
		for _, el := range advancedRadioElements(RadioSetting{Radio: 1, Advanced: &a}, ap, cap, defaultRatePolicy()) {
			if el.Type == 0x25 && len(el.Value) >= 10 && el.Value[6] == 0 && el.Value[7] == 8 {
				wire = el.Value[10:]
			}
		}
		want, err := hex.DecodeString(row.Wire)
		if err != nil || !bytes.Equal(wire, want) {
			t.Fatalf("AP input differs from Go frame: mode%d width%d rssi%v got%x want%x", row.Mode, row.Width, row.RSSI, wire, want)
		}
		cache, err := hex.DecodeString(row.Cache)
		if err != nil || len(cache) != 200 {
			t.Fatal("invalid original AP cache row")
		}
		if int(binary.LittleEndian.Uint16(cache[0x52:])) != row.APMode || int(binary.LittleEndian.Uint16(cache[0x54:])) != row.APWidth || binary.LittleEndian.Uint16(cache[0x62:]) != 64 {
			t.Fatal("native AP conversion output is inconsistent")
		}
		// Seven original routines were executed by the offline tool. This
		// comparison binds Go's emitted bytes to those inputs; model/cache
		// notifications were substitutes, not a running AP or physical driver.
		if len(row.Trace) != 9 {
			t.Fatal("missing native commit sequence", row.Trace)
		}
	}
}
