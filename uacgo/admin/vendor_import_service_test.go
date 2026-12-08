package admin

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"uacgo/cweng"
)

func TestVendorServiceFieldsMatchOriginalRestoreInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-wserv-projection-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Kind    string
			Columns map[string]*string
			Result  int
			Records []string
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 101 {
		t.Fatal("missing original WLAN restore cases", err)
	}
	matched, rejected := 0, 0
	for _, tc := range evidence.Rows {
		// Go does not call the native entry-load service. Unknown columns
		// retain the existing cross-version import-report policy.
		if tc.Kind == "load_failure" || tc.Kind == "unknown_column" {
			continue
		}
		s, supported, err := convertVendorService(radioVendorRow(tc.Columns))
		if tc.Result != 0 {
			if err == nil || !strings.Contains(err.Error(), "NULL WLAN column") {
				t.Fatal("native NULL failure silently became a WLAN", tc, err)
			}
			rejected++
			continue
		}
		if err != nil || !supported || len(tc.Records) != 1 {
			t.Fatal(tc, err)
		}
		raw, err := hex.DecodeString(tc.Records[0])
		if err != nil || len(raw) != 517 {
			t.Fatal("bad original WLAN record", tc)
		}
		u32 := func(at int) int { return int(binary.BigEndian.Uint32(raw[at : at+4])) }
		u16 := func(at int) int { return int(binary.BigEndian.Uint16(raw[at : at+2])) }
		text := func(at, size int) string { return string(bytes.SplitN(raw[at:at+size], []byte{0}, 2)[0]) }
		o, x := s.Options, s.Options.Multicast
		if s.ID != importID("service", u32(128)) || s.SSID != text(304, 49) || o.Description != text(132, 150) || o.NASID != text(0, 128) {
			t.Fatal("native WLAN identity/text differs", tc, s)
		}
		for name, pair := range map[string][2]bool{
			"enable": {s.Enabled, u32(283) == 1}, "autobind": {s.AutoBindFrequencies != nil, u32(287) == 1},
			"isolate": {o.Isolate, u32(354) == 1}, "broadcast": {!s.Hidden, u32(358) == 1},
			"MLO": {o.MLO, u32(296) == 1}, "UTF8": {o.Encoding == "utf-8", u32(300) == 1},
			"limit": {o.RateLimit.Enabled, raw[502] == 1}, "ssid limit": {o.RateLimit.Mode == "ssid", raw[503] == 0},
			"global snooping": {x.GlobalSnooping, raw[506] == 1}, "drop unknown": {x.DropUnknown, raw[507] == 1},
			"snooping": {x.Snooping, raw[515] == 1}, "query": {x.Query, raw[516] == 1},
		} {
			if pair[0] != pair[1] {
				t.Fatal("native WLAN flag differs", name, pair, tc)
			}
		}
		for name, pair := range map[string][2]int{
			"default VLAN": {o.VLAN, u16(291)}, "upload": {o.RateLimit.Upload, u32(494) * 8}, "download": {o.RateLimit.Download, u32(498) * 8},
			"2G multicast rate": {x.Rate2G, u16(508)}, "5G multicast rate": {x.Rate5G, u16(510)},
			"query interval": {x.QueryInterval, u16(512)}, "max response": {x.MaxResponse, int(raw[514])},
		} {
			if pair[0] != pair[1] {
				t.Fatal("native WLAN number differs", name, pair, tc)
			}
		}
		if s.AutoBindFrequencies != nil && int(*s.AutoBindFrequencies) != u16(293) {
			t.Fatal("native auto-bind frequency differs", tc)
		}
		mode := map[string]int{"open": 0, "wpa-psk": 1, "wpa2-psk": 1, "wpa-wpa2-psk": 1, "wpa2-wpa3-psk": 4}[s.Security]
		if mode != u32(362) {
			t.Fatal("native encryption differs", tc, s.Security)
		}
		if mode != 0 && (o.Auth != u32(366) || o.Cipher != u32(370) || o.KeyUpdate != u32(374) || s.Passphrase != text(378, 64)) {
			t.Fatal("native PSK union differs", tc)
		}
		matched++
	}
	if matched != 65 || rejected != 34 {
		t.Fatal("wrong direct WLAN comparison scope", matched, rejected)
	}
}

func TestVendorWLANRestoreTruncationReachesWireAndNULLRejectsBackup(t *testing.T) {
	for _, privateKey := range []string{"'unused'", "NULL"} {
		db := vendorTestDatabase(t, fmt.Sprintf(`CREATE TABLE wserv_tbl(serv_id INTEGER,encryption INTEGER,auth INTEGER,cipher INTEGER,key_update_intv INTEGER,ssid TEXT,ssid_code_type INTEGER,key TEXT,enable TEXT,ssidbrd INTEGER,desc TEXT,isolate INTEGER,default_bind_vlan INTEGER,auto_bind TEXT,default_bind_freq INTEGER,bw_ctrl_enable INTEGER,bw_ctrl_mode INTEGER,up_limit INTEGER,down_limit INTEGER,igmp_snooping_enable TEXT,igmp_snooping_switch TEXT,igmp_query_switch TEXT,igmp_2g_rate INTEGER,igmp_5g_rate INTEGER,igmp_query_interval INTEGER,igmp_max_resp_time INTEGER,priv_key TEXT);
INSERT INTO wserv_tbl VALUES(0,1,2,2,86400,'Restore',1,'synthetic-key','on',1,'test',0,200,'on',257,1,0,256,2560,'on','on','on',262,280,257,1,%s);`, privateKey))
		v, err := ConvertVendorBackup(vendorTestExportFiles(t, 2, map[string][]byte{"wserv.db": db}), "", -1)
		if privateKey == "NULL" {
			if err == nil || !strings.Contains(err.Error(), "NULL WLAN column priv_key") || v != nil {
				t.Fatal("ignored NULL column was accepted by full backup conversion", err)
			}
			continue
		}
		if err != nil || len(v.Config.Services) != 1 {
			t.Fatal("valid restored byte values were rejected", err)
		}
		s := v.Config.Services[0]
		ap := cweng.APStatus{GeneralCapabilities: []uint32{0, 1 << (43 - 32)}}
		found := false
		for _, el := range multicastParameterElements(*s.Options.Multicast, ap) {
			if p, ok := privateEnvelopeValue(el.Value, 0x72); ok {
				found = bytes.Equal(p, []byte{0, 1, 1})
			}
		}
		if !found || s.Options.Multicast.Rate2G != 6 || s.Options.Multicast.Rate5G != 24 {
			t.Fatal("restored truncated IGMP state did not reach the command builder")
		}
		// Restore's byte mask must not leak into a later live ushort edit.
		s.Options.Multicast.QueryInterval = 257
		found = false
		for _, el := range multicastParameterElements(*s.Options.Multicast, ap) {
			if p, ok := privateEnvelopeValue(el.Value, 0x72); ok {
				found = bytes.Equal(p, []byte{1, 1, 1})
			}
		}
		if !found {
			t.Fatal("restore truncation leaked into live query configuration")
		}
	}
}
