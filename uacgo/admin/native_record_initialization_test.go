package admin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"uacgo/cweng"
)

type nativeRFConnectEvidence struct {
	Rows []struct {
		AC, AX, BE, Width, HDAP int
		Fresh                   bool
		Before, After           []string
	}
	Reloads []struct {
		Before, After string
		Columns       map[string]*string
	}
}

func readNativeRFConnectEvidence(t *testing.T) nativeRFConnectEvidence {
	t.Helper()
	b, err := os.ReadFile("../../docs/native-rf-connect-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var e nativeRFConnectEvidence
	if err = json.Unmarshal(b, &e); err != nil || len(e.Rows) != 48 || len(e.Reloads) != 48 {
		t.Fatal("missing original connect/reload records", err)
	}
	return e
}

func nativeInitialRadioCapability(radio uint8, ac, ax, be bool, width int) cweng.RadioCapability {
	return cweng.RadioCapability{RadioID: radio, Band: []string{"2.4 GHz", "5 GHz"}[radio-1], MaxClients: 64, Modes: []int{6, 7, 9, 10, 11, 12, 13}, Bandwidths: []int{0, 1, 2}, Channels: []int{1, 6, 11, 36, 149}, SupportAC: ac, SupportAX: ax, SupportBE: be, DefaultBandwidth: &width}
}

func TestNativeFreshRFInitializationMatchesOriginalConnectChain(t *testing.T) {
	e := readNativeRFConnectEvidence(t)
	for _, row := range e.Rows {
		if !row.Fresh {
			continue
		}
		ap := cweng.APStatus{ID: "native", EntryID: 1, HDAPModel: row.HDAP != 0}
		for i, raw := range row.After {
			expected, err := hex.DecodeString(raw)
			if err != nil {
				t.Fatal(err)
			}
			c := nativeInitialRadioCapability(uint8(i+1), row.AC != 0, row.AX != 0, row.BE != 0, row.Width)
			r := newNativeRadio(ap, c, true)
			got, err := nativeRFChecksumRadio(r, ap, c)
			if err != nil || !bytes.Equal(got.Entry[8:58], expected[8:58]) || got.Entry[72] != expected[72] {
				t.Fatal("fresh native RF differs", row, i, got, err)
			}
		}
	}
}

func TestNativeRFSQLReloadRebuildsOriginalPaddingAndIgnoredFields(t *testing.T) {
	for _, row := range readNativeRFConnectEvidence(t).Reloads {
		r, err := convertVendorRadio(radioVendorRow(row.Columns), "native")
		if err != nil {
			t.Fatal(err)
		}
		before, _ := hex.DecodeString(row.Before)
		after, _ := hex.DecodeString(row.After)
		r.NativeRF = &NativeRFState{Raw: [50]byte(before[8:58]), Known: nativeRFAllKnown}
		a := withNativeRadioAXBytes(*r.Advanced, [8]byte(before[50:58]))
		a.DCS = clonePtr(a.DCS)
		a.DCS.Reselect = true
		r.Advanced = &a
		cfg := Config{Radios: []RadioSetting{r}}
		restoreNativeAXState(&cfg)
		if !restoreNativeRFConfig(&cfg) {
			t.Fatal("reload retained memory padding/error ratio/one-shot action")
		}
		got, err := nativeRFChecksumRadio(cfg.Radios[0], cweng.APStatus{EntryID: 1}, cweng.RadioCapability{})
		if err != nil || !bytes.Equal(got.Entry[8:58], after[8:58]) || cfg.Radios[0].Advanced.DCS.Reselect {
			t.Fatal("reloaded RF differs from original writer+loader", got, after, err)
		}
		if r.NativeRF.Raw != [50]byte(before[8:58]) || !r.Advanced.DCS.Reselect {
			t.Fatal("restore mutated shared input")
		}
		if restoreNativeRFConfig(&cfg) {
			t.Fatal("second reload changed stable source")
		}
	}
}

func TestNativeRFInitializationPersistsOnceAndReconnectRetainsSource(t *testing.T) {
	m, e := testController(t)
	ap := cweng.APStatus{ID: "02:00:00:00:00:91", MAC: "02:00:00:00:00:91", ModelID: 333, EntryID: 1, GeneralCapabilities: []uint32{1<<4 | 1<<9}, Capabilities: []cweng.RadioCapability{nativeInitialRadioCapability(1, false, false, false, -1)}}
	if err := m.registerAPJoin(ap, true); err != nil {
		t.Fatal(err)
	}
	m.inventoryMu.Lock()
	m.identities[ap.ID] = apIdentity{ID: 1, NativeChecksum: &NativeAPChecksumState{Region: 255}}
	m.inventoryMu.Unlock()
	if _, err := m.nativeConfigurationChecksum(ap, m.config); err != nil {
		t.Fatal("fresh native AP still requires legacy checksum fallback", err)
	}
	if len(m.config.Radios) != 1 {
		t.Fatal("Join did not materialize native RF row")
	}
	r := m.config.Radios[0]
	if _, err := nativeRFChecksumRadio(r, ap, ap.Capabilities[0]); err != nil {
		t.Fatal("new RF lacks proven source", err)
	}
	r.NativeRF = clonePtr(r.NativeRF)
	r.NativeRF.put(11, 0x5a)
	r.NativeRF.put16(20, 0x1234)
	r.Advanced = cloneRadio(r).Advanced
	r.Advanced.DCS.Reselect = true
	m.mu.Lock()
	m.config.Radios[0] = r
	m.known[ap.ID] = ap
	m.mu.Unlock()
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, m.config.Radios[0]) {
		t.Fatal("reconnect reran fresh RF initialization")
	}
	if err := atomicJSON(m.path, m.config); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	reloaded := restarted.config.Radios[0]
	if reloaded.NativeRF.Raw[3] != 0 || reloaded.NativeRF.Raw[12] != 0 || reloaded.NativeRF.Raw[13] != 0 || reloaded.Advanced.DCS.Reselect {
		t.Fatal("startup missed native RF SQL boundary")
	}
	// Configuration restore has the same boundary, without restarting the AC.
	backup := ConfigurationBackup{Format: "go-ac-configuration", Schema: 1, Config: m.config}
	if w := callManagement(t, m, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if m.config.Radios[0].NativeRF.Raw[3] != 0 || m.config.Radios[0].Advanced.DCS.Reselect {
		t.Fatal("management restore retained live-only RF state")
	}
}

func TestNativeRFRestoreTraversesAllStoredProfilesWithoutInventingHistory(t *testing.T) {
	a := RadioAdvanced{DCS: &DCSConfig{Reselect: true}}
	r := RadioSetting{Advanced: &a}
	cfg := Config{Radios: []RadioSetting{r}, APDefaults: APOptions{Radios: []RadioSetting{r}}, APProfiles: []APProfile{{Options: APOptions{Radios: []RadioSetting{r}}}}, Groups: []APGroup{{Options: APOptions{Radios: []RadioSetting{r}}}}, Templates: []APTemplate{{Options: APOptions{Radios: []RadioSetting{r}}}}}
	if !restoreNativeRFConfig(&cfg) {
		t.Fatal("missing restore transition")
	}
	for _, rows := range [][]RadioSetting{cfg.Radios, cfg.APDefaults.Radios, cfg.APProfiles[0].Options.Radios, cfg.Groups[0].Options.Radios, cfg.Templates[0].Options.Radios} {
		s := rows[0].NativeRF
		if s == nil || !s.has(11, 1) || !s.has(15, 1) || !s.has(20, 2) || !s.has(29, 1) || s.has(12, 2) || s.has(25, 1) || rows[0].Advanced.DCS.Reselect {
			t.Fatal("reload skipped profile or invented auto-channel/power", rows)
		}
	}
	if !a.DCS.Reselect {
		t.Fatal("restore changed borrowed profile")
	}
}

func TestNativeWLANFreshRecordHasProvenBaselineWithoutGuessingPSKStack(t *testing.T) {
	for _, security := range []string{"open", "wpa2-psk"} {
		s := Service{SSID: "Fresh", Security: security, Passphrase: "synthetic-test-key", Enabled: true}
		var err error
		s.NativeWLAN, err = editedNativeWLANState(nil, s)
		if err != nil {
			t.Fatal(err)
		}
		_, err = nativeWLANChecksumService(s, true, true)
		if (err == nil) != (security == "open") {
			t.Fatal("fresh baseline missed calloc or invented PSK stack", security, err)
		}
		if security != "open" && s.NativeWLAN.has(443, 3) {
			t.Fatal("PSK stack incorrectly marked known")
		}
		// Modify is not add: a legacy prior record cannot claim fresh zero history.
		old := s
		old.NativeWLAN = nil
		s.NativeWLAN, err = editedNativeWLANState(&old, s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = nativeWLANChecksumService(s, true, true); err == nil {
			t.Fatal("modify invented missing prior source")
		}
	}
}
