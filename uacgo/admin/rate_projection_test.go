package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestRateProjectionAndFullRadioPacketsMatchOriginalGetters(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-rate-projection-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Policy RatePolicy
			Band   int
			AC, AX bool
			Native string `json:"native_rate_record"`
			Wire   [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 52 {
		t.Fatal("missing original packet/getter evidence", err)
	}
	for _, row := range evidence.Rows {
		if err := validateRates(row.Policy); err != nil {
			t.Fatal("invalid native input fixture", err)
		}
		native := nativeRateChecksum(row.Policy)
		if hex.EncodeToString(native[:]) != row.Native {
			t.Fatal("native rate MD5 record differs", row.Policy, native, row.Native)
		}
		cap := cweng.RadioCapability{RadioID: 1, Band: []string{"2.4 GHz", "5 GHz"}[row.Band], SupportAC: row.AC, MaxClients: 64}
		ap := cweng.APStatus{Capabilities: []cweng.RadioCapability{cap}}
		if row.AX {
			ap.GeneralCapabilities = []uint32{0, 0, 1 << 6}
		}
		a := defaultRadioAdvanced(cap)
		var got []capwap.Element
		for _, el := range advancedRadioElements(RadioSetting{Radio: 1, Advanced: &a}, ap, cap, row.Policy) {
			if el.Type == 0x25 && len(el.Value) >= 10 {
				typ := binary.BigEndian.Uint16(el.Value[6:])
				if typ == 0xa || typ == 0x2b || typ == 0xa0 {
					got = append(got, el)
				}
			}
		}
		if len(got) != len(row.Wire) {
			t.Fatal("native rate element count differs", row, got)
		}
		for i, pair := range row.Wire {
			var typ uint16
			var value string
			if len(pair) != 2 || json.Unmarshal(pair[0], &typ) != nil || json.Unmarshal(pair[1], &value) != nil {
				t.Fatal("invalid native rate pair", pair)
			}
			if binary.BigEndian.Uint16(got[i].Value[6:]) != typ || hex.EncodeToString(got[i].Value[10:]) != value {
				t.Fatal("full radio packet rate differs from native getters", row.Policy, got[i], pair)
			}
		}
	}
}

func TestCompleteRadioRequestStartsWithSelectedRatePolicy(t *testing.T) {
	for _, mode := range []string{"configured", "disabled", "outside-scope"} {
		t.Run(mode, func(t *testing.T) {
			m, e := testController(t)
			f, ap := newDeferredAP(t, e)
			cap := cweng.RadioCapability{RadioID: 1, Band: "2.4 GHz", MaxSSID: 1, MaxClients: 64, Modes: []int{6}, Bandwidths: []int{0}, Channels: []int{1, 6, 11}}
			ap.Capabilities = []cweng.RadioCapability{cap}
			p := defaultRatePolicy()
			p.G.Basic, p.G.Supported = []float64{12}, []float64{24, 54}
			p.N.Supported = 7
			want := p
			if mode == "disabled" {
				p.Enabled, want = false, defaultRatePolicy()
			}
			if mode == "outside-scope" {
				p.APs, want = []string{"different-ap"}, defaultRatePolicy()
			}
			a := defaultRadioAdvanced(cap)
			on := true
			r := RadioSetting{AP: ap.ID, Radio: 1, Enabled: &on, Advanced: &a}
			cfg := Config{Version: 1, Rates: &p, Radios: []RadioSetting{r}}
			m.config, m.known[ap.ID] = cfg, ap
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			m.observeRateDatabase(ctx, ap)
			m.reconcileRadio(ctx, ap, r, cfg)
			waitRadioSubmission(t, m, ap, 1)
			m.observeRateDatabase(ctx, ap)
			checksumReceiptBarrier(t, m, ap)
			if st := m.status[ap.ID+"/radio:1"]; st.State != "acknowledged" {
				t.Fatal(st)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			found := 0
			for _, packet := range f.packets {
				for _, el := range packet.Elements {
					if el.Type == 0x25 && len(el.Value) >= 10 && binary.BigEndian.Uint16(el.Value[6:]) == 0xa {
						found++
						if !bytes.Equal(el.Value[10:], legacyRateValue(want, 1)) {
							t.Fatal("RF request staged a temporary default rate policy", el.Value[10:])
						}
					}
				}
			}
			if found != 1 {
				t.Fatal("missing complete RF request's rate", found)
			}
		})
	}
}

func TestLegacyRadioAdapterUsesCurrentRateDatabase(t *testing.T) {
	p := defaultRatePolicy()
	p.B.Basic, p.B.Supported = []float64{2}, []float64{11}
	p.N.Supported = 7
	ap := cweng.APStatus{ID: "ap", Capabilities: []cweng.RadioCapability{{RadioID: 1, Band: "2.4 GHz"}}}
	m, _ := testController(t)
	m.config.Rates = &p
	rows := (adminWservice{m}).Radios(ap)
	if len(rows) != 1 || !bytes.Equal(rows[0].Rate.AssembleValue(), legacyRateValue(p, 1)) {
		t.Fatal("legacy adapter ignored the active rate DB", rows)
	}
}
