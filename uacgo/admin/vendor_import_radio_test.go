package admin

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"uacgo/cweng"
)

func radioVendorRow(columns map[string]*string) vendorRow {
	r := vendorRow{data: map[string]string{}, used: map[string]bool{}, nulls: map[string]bool{}}
	for key, value := range columns {
		if value == nil {
			r.nulls[key] = true
		} else {
			r.data[key] = *value
		}
	}
	return r
}

func TestVendorRadioFieldsMatchOriginalRestoreInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-radio-projection-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Kind, Changed, Record string
		Columns               map[string]*string
		Kick                  bool `json:"kick_support"`
		Result                int
	}
	var evidence struct{ Rows, EdgeRows []row }
	// The evidence name is snake_case; retain explicit decoding of that key.
	var input struct {
		Rows []row
		Edge []row `json:"edge_rows"`
	}
	if err := json.Unmarshal(b, &input); err != nil || len(input.Rows) != 32 || len(input.Edge) != 79 {
		t.Fatal("missing original RF restore evidence", err)
	}
	evidence.Rows, evidence.EdgeRows = input.Rows, input.Edge
	matched, rejected := 0, 0
	for _, tc := range append(evidence.Rows, evidence.EdgeRows...) {
		// The standalone controller supports RSSI kick; native profile0 is
		// recorded but is not claimed as a Go profile in this comparison.
		if !tc.Kick {
			continue
		}
		r, err := convertVendorRadio(radioVendorRow(tc.Columns), "fixture")
		if tc.Result != 0 {
			if err == nil || !strings.Contains(err.Error(), "NULL radio column") {
				t.Fatal("native NULL failure was silently converted", tc, err)
			}
			rejected++
			continue
		}
		if err != nil {
			t.Fatal(tc, err)
		}
		raw, err := hex.DecodeString(tc.Record)
		if err != nil || len(raw) != 84 {
			t.Fatal("invalid native RF record", tc)
		}
		u16 := func(at int) int { return int(binary.BigEndian.Uint16(raw[at:])) }
		s8 := func(at int) int { return int(int8(raw[at])) }
		channel := int(int16(u16(12)))
		if channel == -1 {
			channel = 0
		}
		a, d, x := r.Advanced, r.Advanced.DCS, r.Advanced.Reject
		projected, err := nativeRFChecksumRadio(r, cweng.APStatus{EntryID: 1}, cweng.RadioCapability{})
		if err != nil || string(projected.Entry[8:58]) != string(raw[8:58]) || projected.Entry[72] != raw[72] {
			t.Fatal("complete native RF checksum record differs", tc, projected, err)
		}
		if got := nativeRadioAXBytes(*a); got != [8]byte(raw[50:58]) {
			t.Fatal("native AX bytes differ, including unset", got, raw[50:58], tc)
		}
		ints := map[string][2]int{
			"radio": {int(r.Radio), int(binary.BigEndian.Uint32(raw[:4]) & 15)}, "band": {*r.Frequency, s8(8)},
			"channel": {*r.Channel, channel}, "power-level": {*r.PowerLevel, s8(25)},
			"mode": {a.Mode, s8(9)}, "width": {a.Bandwidth, int(raw[10])}, "clients": {a.MaxClients, u16(26)},
			"antenna": {a.Antenna, int(raw[28])}, "fragmentation": {a.Fragmentation, u16(30)}, "beacon": {a.Beacon, u16(32)},
			"rts": {a.RTS, u16(36)}, "dtim": {a.DTIM, int(raw[38])}, "management-rate": {a.ManagementRate, s8(41)},
			"rssi": {a.RSSIThreshold, s8(44)}, "kick-rssi": {a.RSSIKickThreshold, s8(46)}, "gi": {a.GI, s8(55)},
			"dcs-mode": {d.Mode, s8(14)}, "interval": {d.Interval, u16(16)}, "occupancy": {d.Occupancy, u16(18)}, "tolerance": {d.Tolerance, u16(22)},
			"reject-rssi": {x.Threshold, s8(47)}, "reject-difference": {x.Difference, int(raw[49])},
		}
		for key, pair := range ints {
			if pair[0] != pair[1] {
				t.Fatal("native numeric field differs", key, pair, tc)
			}
		}
		for at, actual := range map[int]bool{24: d.Online, 34: a.Airtime, 39: a.WMM, 40: a.BroadcastProbe, 42: a.ShortGI, 43: a.RSSIRestrict, 45: a.RSSIKick, 48: x.Enabled, 50: a.DownlinkMUMIMO, 51: a.UplinkMUMIMO, 52: a.DownlinkOFDMA, 53: a.UplinkOFDMA, 54: a.TWT, 56: a.Enable6G, 57: a.PSC6G, 72: *r.Enabled, 73: d.Reselect} {
			expected := raw[at] == 1
			if at == 34 { // Native airtime is a uint16.
				expected = u16(at) == 1
			}
			if actual != expected {
				t.Fatal("native switch field differs", at, actual, expected, tc)
			}
		}
		matched++
	}
	if matched != 86 || rejected != 9 {
		t.Fatal("unexpected directly checked scope", matched, rejected)
	}
}

func TestVendorAutomaticRadioImportDoesNotReplayReselect(t *testing.T) {
	for _, channel := range []int{-1, 65535} {
		t.Run(fmt.Sprint(channel), func(t *testing.T) {
			db := vendorTestDatabase(t, fmt.Sprintf(`CREATE TABLE rdmngrTable(rf_id INTEGER,freq_band INTEGER,mode INTEGER,bandwidth INTEGER,channel INTEGER,power_level INTEGER,max_usr INTEGER,antenna INTEGER,frag_thr INTEGER,rts_thr INTEGER,bcn_intvl INTEGER,dtim_prd INTEGER,manage_frame_rate INTEGER,wmm TEXT,rf_state TEXT,gi_mode INTEGER,rf_check_circle INTEGER,rf_chnl_occup_threshold INTEGER,rf_chnl_tolerance INTEGER,reject_limit INTEGER,reject_diff INTEGER,rf_chnl_reselect TEXT);
INSERT INTO rdmngrTable VALUES(17,0,6,2,%d,6,100,0,2346,2346,100,1,11,'on','on',-1,8,50,20,-60,6,'on');`, channel))
			v, err := ConvertVendorBackup(vendorTestExportFiles(t, 2, map[string][]byte{"rdmngr.db": db}), "", -1)
			if err != nil {
				t.Fatal(err)
			}
			// Conversion freezes shared advanced fields into a template and
			// leaves scalar AP overrides separate. Read the actual inheritance.
			rows := inheritedRadioSettings(v.Config, "02:00:00:00:00:01")
			if len(rows) != 1 {
				t.Fatal("missing imported radio", rows)
			}
			r := rows[0]
			if r.Channel == nil || r.Advanced == nil {
				t.Fatalf("missing imported full radio: %+v; rows=%+v", r, v.Config.Radios)
			}
			if *r.Channel != 0 || r.Advanced.DCS != nil && r.Advanced.DCS.Reselect {
				t.Fatal("automatic channel lost or one-shot action restored", r)
			}
			found := false
			for _, el := range advancedRadioElements(r, cweng.APStatus{}, cweng.RadioCapability{}, defaultRatePolicy()) {
				if el.Type == 0x404 {
					found = true
					if len(el.Value) != 8 && len(el.Value) != 19 || el.Value[2] != 0 || len(el.Value) == 19 && el.Value[18] != 0 {
						t.Fatal("imported RF command replays a saved reselect", el.Value)
					}
				}
			}
			if !found {
				t.Fatal("missing channel control")
			}
		})
	}
}

func TestVendorRadioSQLNullFailsBeforePublishingConfiguration(t *testing.T) {
	db := vendorTestDatabase(t, `CREATE TABLE rdmngrTable(rf_id INTEGER,freq_band INTEGER,mode INTEGER,rf_state TEXT); INSERT INTO rdmngrTable VALUES(17,0,6,NULL);`)
	if _, err := ConvertVendorBackup(vendorTestExportFiles(t, 2, map[string][]byte{"rdmngr.db": db}), "", -1); err == nil || !strings.Contains(err.Error(), "NULL radio column rf_state") {
		t.Fatal("invalid native RF row was silently converted", err)
	}
}
