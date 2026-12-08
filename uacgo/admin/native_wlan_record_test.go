package admin

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"uacgo/cweng"
)

type nativeWLANDigest struct {
	IGMP, Disabled, MLO bool
	MD5                 string
}

type nativeWLANOracle struct {
	Fixture struct {
		Radio, Rates string
		VLAN         uint16
	}
	SQL []struct {
		Columns map[string]*string
		Record  string
		Digests []nativeWLANDigest
	}
	Rows []struct {
		Op                      string
		Encryption, Seed        int
		Enabled, MLO, Interval  int
		Input                   map[string]json.RawMessage
		Before, After, Restored string
		Digests                 []nativeWLANDigest
		RestoredDigests         []nativeWLANDigest `json:"restored_digests"`
	}
}

func readNativeWLANOracle(t *testing.T) nativeWLANOracle {
	t.Helper()
	b, err := os.ReadFile("../../docs/native-wlan-record-lifecycle-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence nativeWLANOracle
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.SQL) != 71 || len(evidence.Rows) != 144 {
		t.Fatal("missing original WLAN lifecycle/digest cases", err)
	}
	return evidence
}

func nativeWLANSourceFromRecord(t *testing.T, record []byte) *NativeWLANState {
	t.Helper()
	if len(record) != 517 {
		t.Fatal("invalid native service record")
	}
	s := NativeWLANState{MLO: binary.BigEndian.Uint32(record[296:300]), MLOKnown: true}
	for at := 300; at < 517; at++ {
		s.put(at, record[at])
	}
	return storedNativeWLANState(s, int(binary.BigEndian.Uint32(record[362:366])))
}

func compareNativeWLANDigests(t *testing.T, evidence nativeWLANOracle, service Service, expected []nativeWLANDigest) {
	t.Helper()
	radio, err := hex.DecodeString(evidence.Fixture.Radio)
	if err != nil || len(radio) != 84 {
		t.Fatal("bad native RF fixture")
	}
	rates, err := hex.DecodeString(evidence.Fixture.Rates)
	if err != nil || len(rates) != 72 || len(expected) != 8 {
		t.Fatal("bad native rate/digest fixture")
	}
	for _, row := range expected {
		s, err := nativeWLANChecksumService(service, row.IGMP, row.MLO)
		if err != nil {
			t.Fatal(err)
		}
		db := cweng.V4ChecksumDatabase{
			Capability43: row.IGMP, Capability63: row.Disabled, SSIDMLO: row.MLO,
			Radios:   []cweng.V4ChecksumRadio{{Number: 1, Used: true, SupportAC: true, Entry: [84]byte(radio)}},
			Rates:    [72]byte(rates),
			Services: []cweng.V4ChecksumService{s},
			Bindings: []cweng.V4ChecksumBinding{{Radio: 1, Slot: 1, Service: 0, VLAN: evidence.Fixture.VLAN}},
		}
		sum := db.Checksum()
		if hex.EncodeToString(sum[:]) != row.MD5 {
			t.Fatal("typed WLAN source differs from original callback/MD5", row, hex.EncodeToString(sum[:]))
		}
	}
}

func TestNativeWLANSQLFullCoreAndMD5MatchOriginalInstructions(t *testing.T) {
	evidence := readNativeWLANOracle(t)
	for _, row := range evidence.SQL {
		s, supported, err := convertVendorService(radioVendorRow(row.Columns))
		if err != nil || !supported {
			t.Fatal(err)
		}
		original, _ := hex.DecodeString(row.Record)
		projected, err := nativeWLANChecksumService(s, true, true)
		if err != nil || !bytes.Equal(projected.Entry[300:], original[300:]) ||
			!bytes.Equal(projected.Entry[283:287], original[283:287]) || !bytes.Equal(projected.Entry[296:300], original[296:300]) {
			t.Fatal("complete217-byte SQL core/control words differ", row, err)
		}
		if s.Security != "open" && ([64]byte(s.NativeWLAN.Core[78:142]) != [64]byte{} || s.NativeWLAN.has(378, 64)) {
			t.Fatal("opaque metadata retained a second copy of the PSK")
		}
		compareNativeWLANDigests(t, evidence, s, row.Digests)
	}
}

func serviceFromNativeWLANJCS(t *testing.T, input map[string]json.RawMessage) Service {
	t.Helper()
	columns := map[string]*string{}
	for key, value := range input {
		var s string
		if len(value) != 0 && value[0] == '"' {
			if err := json.Unmarshal(value, &s); err != nil {
				t.Fatal(err)
			}
		} else {
			s = string(value)
		}
		columns[key] = &s
	}
	s, supported, err := convertVendorService(radioVendorRow(columns))
	if err != nil || !supported {
		t.Fatal(err)
	}
	// This is a live JCS input, so undo SQL-only byte truncation.
	number := func(key string) int { n, _ := strconv.Atoi(string(input[key])); return n }
	s.Options.Multicast.Rate2G = number("igmp_2g_rate")
	s.Options.Multicast.Rate5G = number("igmp_5g_rate")
	s.Options.Multicast.QueryInterval = number("igmp_query_interval")
	s.NativeWLAN = nil
	return s
}

func TestNativeWLANJCSKnownBytesObservedSourceAndSQLReloadMatchOriginalInstructions(t *testing.T) {
	evidence := readNativeWLANOracle(t)
	for _, row := range evidence.Rows {
		s := serviceFromNativeWLANJCS(t, row.Input)
		var previous *Service
		if row.Op == "modify" {
			before, _ := hex.DecodeString(row.Before)
			old := s
			old.NativeWLAN = nativeWLANSourceFromRecord(t, before)
			previous = &old
		}
		var err error
		s.NativeWLAN, err = editedNativeWLANState(previous, s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := projectNativeWLANState(s)
		if err != nil {
			t.Fatal(err)
		}
		after, _ := hex.DecodeString(row.After)
		for at := 300; at < 517; at++ {
			if row.Encryption != 0 && at >= 443 && at <= 445 {
				if got.has(at, 1) || after[at] != byte(row.Seed) {
					t.Fatal("uninitialized native stack bytes were guessed", row.Op, at, row.Seed)
				}
			} else if !got.has(at, 1) || got.Core[at-300] != after[at] {
				t.Fatal("native JCS known byte differs", row.Op, row.Encryption, at, got.Core[at-300], after[at])
			}
		}
		if row.Encryption != 0 {
			if _, err := nativeWLANChecksumService(s, true, true); err == nil {
				t.Fatal("unobserved stack padding produced a complete native digest input")
			}
		} else {
			compareNativeWLANDigests(t, evidence, s, row.Digests)
		}
		// Once actual native source bytes have been observed, the complete
		// record/digest can be compared. This does not derive stack history.
		observed := s
		observed.NativeWLAN = nativeWLANSourceFromRecord(t, after)
		compareNativeWLANDigests(t, evidence, observed, row.Digests)
		cfg := Config{Services: []Service{s}}
		if _, err := restoreNativeWLANConfig(&cfg); err != nil {
			t.Fatal(err)
		}
		restored, _ := hex.DecodeString(row.Restored)
		projected, err := nativeWLANChecksumService(cfg.Services[0], true, true)
		if err != nil || !bytes.Equal(projected.Entry[300:], restored[300:]) {
			t.Fatal("Go startup differs from original SQL reload", row.Op, row.Encryption, err)
		}
		compareNativeWLANDigests(t, evidence, cfg.Services[0], row.RestoredDigests)
	}
}

func TestNativeWLANRestartRestoreRetainsNativeBoundaryAndManualEditorValidates(t *testing.T) {
	m, e := testController(t)
	s := Service{SSID: "Lifecycle", Security: "wpa2-psk", Passphrase: "synthetic-test-key", Enabled: true, Radios: []uint8{1}}
	o := serviceOptions(s)
	o.RateLimit = &WirelessRateLimit{Mode: "client"}
	o.Multicast = &MulticastOptions{ConfigureGlobal: true, GlobalSnooping: true, Snooping: true, Query: true, Rate2G: 6, Rate5G: 24, QueryInterval: 257, MaxResponse: 10}
	s.Options = &o
	saved, err := m.saveService(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nativeWLANChecksumService(saved, true, true); err == nil {
		t.Fatal("live PSK edit invented unobserved padding")
	}
	get := httptest.NewRecorder()
	m.Handler().ServeHTTP(get, httptest.NewRequest("GET", "http://localhost/api/config", nil))
	if get.Code != 200 || bytes.Contains(get.Body.Bytes(), []byte("synthetic-test-key")) || bytes.Contains(get.Body.Bytes(), []byte("native_wlan_state")) {
		t.Fatal("public config leaked a PSK or opaque source metadata")
	}
	backup := ConfigurationBackup{Format: "go-ac-configuration", Schema: 1, Config: m.snapshot()}
	if w := callManagement(t, m, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	x := m.config.Services[0].Options.Multicast
	if x.QueryInterval != 1 || x.MaxResponse != 10 || !nativeWLANRestoredMulticastMatches(m.config.Services[0]) {
		t.Fatal("restore rejected or normalized away the native SQL boundary", x)
	}
	if _, err := nativeWLANChecksumService(m.config.Services[0], true, true); err != nil {
		t.Fatal("SQL restore did not establish zero padding", err)
	}
	restarted, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal("startup rejected a valid native SQL restore result", err)
	}
	if restarted.config.Services[0].Options.Multicast.QueryInterval != 1 || restarted.config.Services[0].Passphrase != "synthetic-test-key" {
		t.Fatal("restart lost restored bytes or the current credential")
	}
	before := restarted.snapshot()
	if changed, err := restoreNativeWLANConfig(&before); err != nil || changed {
		t.Fatal("repeat startup changed an already restored WLAN", changed, err)
	}
	// A forged source tag cannot authorize a new invalid full editor input.
	forged := restarted.config.Services[0]
	b, _ := json.Marshal(forged)
	w := httptest.NewRecorder()
	restarted.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/services", bytes.NewReader(b)))
	if w.Code != 400 {
		t.Fatal("incoming metadata bypassed normal multicast validation", w.Code, w.Body.String())
	}
	// A partial metadata edit keeps the retained native multicast settings.
	partial := Service{ID: forged.ID, SSID: "Renamed", Security: forged.Security, Enabled: true, Radios: forged.Radios}
	updated, err := restarted.saveService(partial)
	if err != nil || updated.Passphrase != "synthetic-test-key" || updated.Options.Multicast.QueryInterval != 1 {
		t.Fatal("unrelated edit lost retained SQL state", err)
	}
	if [64]byte(updated.NativeWLAN.Core[78:142]) != [64]byte{} || updated.NativeWLAN.has(378, 64) {
		t.Fatal("saved metadata duplicated the current key")
	}
}

func TestNativeWLANProjectionRejectsMissingFieldsAndPreservesSourceOwnership(t *testing.T) {
	s := Service{ID: "legacy", SSID: "Unknown", Security: "wpa2-psk", Passphrase: "synthetic-test-key", Enabled: true}
	if _, err := nativeWLANChecksumService(s, false, false); err == nil {
		t.Fatal("legacy metadata invented unknown source bytes")
	}
	evidence := readNativeWLANOracle(t)
	var row Service
	for _, source := range evidence.SQL {
		candidate, supported, err := convertVendorService(radioVendorRow(source.Columns))
		if err == nil && supported && candidate.Security == "wpa2-psk" {
			row = candidate
			break
		}
	}
	before := *row.NativeWLAN
	row.Passphrase = "changed-current-key"
	if _, err := nativeWLANChecksumService(row, true, true); err != nil || !reflect.DeepEqual(before, *row.NativeWLAN) {
		t.Fatal("projection mutated source metadata", err)
	}
	projection, _ := projectNativeWLANState(row)
	if !bytes.HasPrefix(projection.Core[78:142], []byte("changed-current-key")) {
		t.Fatal("projection used an obsolete source credential")
	}
}
