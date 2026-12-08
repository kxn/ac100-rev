package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

type nativeChecksumAdapterRow struct {
	Role                     uint8
	Cap43, Cap63, Cap65, MLO bool
	RadioMask                uint8 `json:"radio_mask"`
	MD5                      string
}

type nativeChecksumAdapterOracle struct {
	Fixture struct {
		Radios     []string
		Services   []map[string]*string
		RatePolicy RatePolicy `json:"rate_policy"`
		Bindings   []struct {
			Radio, Slot uint8
			Service     int
			VLAN        int
		}
		IPs    []map[string]*string
		Region uint8
	}
	Rows []nativeChecksumAdapterRow
}

func readNativeChecksumAdapterOracle(t *testing.T) nativeChecksumAdapterOracle {
	t.Helper()
	b, err := os.ReadFile("../../docs/native-checksum-adapter-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var oracle nativeChecksumAdapterOracle
	if err := json.Unmarshal(b, &oracle); err != nil || len(oracle.Rows) != 48 {
		t.Fatal("missing native integration vectors", err)
	}
	return oracle
}

func configureNativeChecksumFixture(t *testing.T, m *Manager, ap cweng.APStatus, evidence nativeChecksumAdapterOracle, row nativeChecksumAdapterRow) (cweng.APStatus, Config) {
	t.Helper()
	ap.EntryID, ap.Radios = 1, 2
	ap = frequencyRoleAP(row.Role, ap, "parent")
	ap.GeneralCapabilities = []uint32{1 << 4, 0, 0}
	for _, cap := range []struct {
		bit uint8
		on  bool
	}{{43, row.Cap43}, {63, row.Cap63}, {65, row.Cap65}} {
		if cap.on {
			ap.GeneralCapabilities[cap.bit/32] |= 1 << (cap.bit % 32)
		}
	}
	ap.Capabilities = nil
	cfg := Config{Rates: clonePtr(&evidence.Fixture.RatePolicy)}
	for i, record := range evidence.Fixture.Radios {
		b, err := hex.DecodeString(record)
		if err != nil || len(b) != 84 {
			t.Fatal("bad native RF input", err)
		}
		on := row.RadioMask&(1<<i) != 0
		cfg.Radios = append(cfg.Radios, RadioSetting{AP: ap.ID, Radio: uint8(i + 1), Enabled: &on, NativeRF: &NativeRFState{Raw: [50]byte(b[8:58]), Known: nativeRFAllKnown}})
		ap.Capabilities = append(ap.Capabilities, cweng.RadioCapability{RadioID: uint8(i + 1), SupportAC: true, MaxSSID: 2, Band: []string{"2.4 GHz", "5 GHz"}[i]})
	}
	for i, columns := range evidence.Fixture.Services {
		s, supported, err := convertVendorService(radioVendorRow(columns))
		if err != nil || !supported {
			t.Fatal("bad native WLAN input", err)
		}
		s.ID, s.APs, s.AutoBindFrequencies = fmt.Sprint("native-", i), []string{ap.ID}, nil
		s.APBindings = []ServiceAPBinding{{AP: ap.ID}}
		cfg.Services = append(cfg.Services, s)
	}
	m.assignments[ap.ID] = map[string]map[uint8]uint8{}
	for _, b := range evidence.Fixture.Bindings {
		s := &cfg.Services[b.Service]
		s.APBindings[0].Radios = append(s.APBindings[0].Radios, ServiceRadioBinding{Radio: b.Radio, WLAN: b.Slot, VLAN: b.VLAN})
		if m.assignments[ap.ID][s.ID] == nil {
			m.assignments[ap.ID][s.ID] = map[uint8]uint8{}
		}
		m.assignments[ap.ID][s.ID][b.Radio] = b.Slot
	}
	for _, columns := range evidence.Fixture.IPs {
		ip, err := convertVendorMulticast(radioVendorRow(columns))
		if err != nil {
			t.Fatal(err)
		}
		cfg.MulticastGroups = append(cfg.MulticastGroups, ip)
	}
	state := &NativeAPChecksumState{Region: evidence.Fixture.Region}
	if row.MLO {
		state.SSIDMLO = 1
	}
	m.identities[ap.ID] = apIdentity{ID: 1, NativeChecksum: state}
	return ap, cfg
}

func TestNativeChecksumConfigAggregateMatchesOriginalInstructions(t *testing.T) {
	evidence := readNativeChecksumAdapterOracle(t)
	for _, row := range evidence.Rows {
		m := &Manager{identities: map[string]apIdentity{}, assignments: WLANAssignments{}}
		ap, cfg := configureNativeChecksumFixture(t, m, cweng.APStatus{ID: "native"}, evidence, row)
		sum, err := m.nativeConfigurationChecksum(ap, cfg)
		if err != nil || hex.EncodeToString(sum[:]) != row.MD5 {
			t.Fatal("typed aggregate differs from original DB iterators/MD5", row, hex.EncodeToString(sum[:]), err)
		}
	}
}

func TestNativeChecksumCommitSendsNativeBytesAndIgnoresSessionAndOtherAPState(t *testing.T) {
	evidence := readNativeChecksumAdapterOracle(t)
	row := nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3}
	for _, candidate := range evidence.Rows {
		if candidate.Role == 0 && candidate.Cap43 && candidate.Cap63 && candidate.Cap65 && !candidate.MLO && candidate.RadioMask == 3 {
			row = candidate
		}
	}
	if row.MD5 == "" {
		t.Fatal("native wire oracle missing")
	}
	m, f, ap := multicastDispatchFixture(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, row)
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	_, generation, _ := m.masterPolicyContext(context.Background(), ap)
	if !m.dirtyWLANConfiguration(ap, generation) {
		t.Fatal("native producer epoch invalid")
	}
	m.commitAP(context.Background(), ap, cfg)
	expireChecksumTimers(t, m)
	altered := cfg
	altered.Version = 1234
	altered.ClientLabels = map[string]ClientLabel{"02:00:00:00:00:01": {Name: "unrelated"}}
	altered.Radios = append(append([]RadioSetting{}, cfg.Radios...), RadioSetting{AP: "another-ap", Radio: 1})
	for i := 0; i < 3; i++ {
		ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
		sum, err := m.nativeConfigurationChecksum(ap, altered)
		if err != nil || hex.EncodeToString(sum[:]) != row.MD5 {
			t.Fatal("session or unrelated state contaminated the native digest", sum, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.packets) != 1 || hex.EncodeToString(f.packets[0].Elements[0].Value[10:]) != row.MD5 {
		t.Fatal("runtime did not send native private41 bytes", len(f.packets))
	}
}

func TestNativeChecksumRejectsUnknownSourcesAndSkipsUnusedModules(t *testing.T) {
	evidence := readNativeChecksumAdapterOracle(t)
	for _, kind := range []string{"rf", "wlan", "ip", "ap"} {
		m := &Manager{identities: map[string]apIdentity{}, assignments: WLANAssignments{}}
		ap, cfg := configureNativeChecksumFixture(t, m, cweng.APStatus{ID: "native"}, evidence, nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3})
		switch kind {
		case "rf":
			cfg.Radios[0].NativeRF.Known &^= 1 << 3
		case "wlan":
			cfg.Services[0].NativeWLAN.forget(353, 1)
		case "ip":
			cfg.MulticastGroups[0].NativeIP = nil
		case "ap":
			m.identities[ap.ID] = apIdentity{}
		}
		before, _ := json.Marshal(cfg)
		if _, err := m.nativeConfigurationChecksum(ap, cfg); err == nil {
			t.Fatal("unknown source was fabricated", kind)
		}
		after, _ := json.Marshal(cfg)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("read-only projection mutated source", kind)
		}
		// Role5 bypasses all WLAN/IP/AP state, but never enabled RF.
		ap = frequencyRoleAP(5, ap, "parent")
		if _, err := m.nativeConfigurationChecksum(ap, cfg); (err == nil) != (kind != "rf") {
			t.Fatal("role5 callback boundary differs", kind, err)
		}
	}
}

func TestNativeChecksumConfiguredBindingDoesNotDependOnWireOwnership(t *testing.T) {
	evidence := readNativeChecksumAdapterOracle(t)
	m := &Manager{identities: map[string]apIdentity{}, assignments: WLANAssignments{}}
	ap, cfg := configureNativeChecksumFixture(t, m, cweng.APStatus{ID: "native"}, evidence, nativeChecksumAdapterRow{Cap43: true, Cap63: true, RadioMask: 3})
	original, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Services[0].APBindings[0].Radios[0].WLAN = 3
	first, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil || first == original {
		t.Fatal("concrete DB slot change was not reflected before AP transmission", err)
	}
	m.assignments[ap.ID][cfg.Services[0].ID][1] = 3
	second, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil || first != second {
		t.Fatal("wire staging changed an already-configured native DB binding", err)
	}
	// A cap63-disabled binding still contributes after wire ownership is
	// released. Its configured slot is independent of that Go reservation.
	before, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	delete(m.assignments[ap.ID], cfg.Services[1].ID)
	after, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil || before != after {
		t.Fatal("disabled configured binding disappeared with wire ownership", err)
	}
}

func TestNativeAPChecksumStateSurvivesBackupAndJoinWithoutResettingMLO(t *testing.T) {
	m, _ := testController(t)
	mac := "02:00:00:00:00:51"
	ap := &cweng.APEntry{MAC: mac, ModelID: 17, SubCapabilities: map[uint16]uint32{95: 2}}
	if err := m.UpsertAP(ap, nil); err != nil {
		t.Fatal(err)
	}
	if got := m.identities[mac].NativeChecksum; got == nil || got.Region != 255 || got.SSIDMLO != 1 {
		t.Fatal("fresh initializer/Join source differs", got)
	}
	ap.SubCapabilities = nil
	if err := m.UpsertAP(ap, nil); err != nil {
		t.Fatal(err)
	}
	if m.identities[mac].NativeChecksum.SSIDMLO != 1 {
		t.Fatal("Join without subcap95 reset sticky MLO support")
	}
	columns := map[string]*string{}
	for k, v := range map[string]string{"entry_id": "1", "model_id": "17", "hardware_ver": "2.0", "ap_role": "normal", "region_code": "511", "ssid_mlo_support": "258"} {
		value := v
		columns[k] = &value
	}
	row, err := readVendorAPInventoryRow(radioVendorRow(columns), mac)
	if err != nil || row.NativeChecksum.Region != 255 || row.NativeChecksum.SSIDMLO != 2 {
		t.Fatal("SQL char source bytes were normalized to policy booleans", row.NativeChecksum, err)
	}
	generation := m.masterPolicyGenerations[mac]
	backup := ConfigurationBackup{Format: "go-ac-configuration", Schema: 1, Config: m.config, APInventory: []APInventoryEntry{row.APInventoryEntry}}
	// Restore must replace source bytes even for an existing live identity,
	// while preserving that identity's session/ID allocation.
	if w := callManagement(t, m, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if m.masterPolicyGenerations[mac] <= generation || m.batchRevision[mac] == 0 {
		t.Fatal("restored native source did not invalidate old marker work")
	}
	if got := m.identities[mac].NativeChecksum; got == nil || got.Region != 255 || got.SSIDMLO != 2 {
		t.Fatal("restore did not update existing source state", got)
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	entries, err := m.apBackupLocked()
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if err != nil || len(entries) != 1 || entries[0].NativeChecksum.SSIDMLO != 2 {
		t.Fatal("backup lost AP checksum source", entries, err)
	}
	entries[0].NativeChecksum.SSIDMLO = 0
	if m.identities[mac].NativeChecksum.SSIDMLO != 2 {
		t.Fatal("backup mutated live source")
	}
	columns["region_code"] = nil
	if _, err := readVendorAPInventoryRow(radioVendorRow(columns), mac); err == nil {
		t.Fatal("NULL native region accepted")
	}
}

func TestNativeAPRegionWriteSurvivesOverrideRemovalAndRejectsOldEpoch(t *testing.T) {
	evidence := readNativeChecksumAdapterOracle(t)
	m, _, ap := multicastDispatchFixture(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3})
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	region := uint8(7)
	cfg.APDefaults.RegionCode = &region
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	before, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.APDefaults.RegionCode = nil
	after, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil || before != after {
		t.Fatal("override removal resurrected the backup region byte", err)
	}
	b, err := os.ReadFile(m.inventoryPath())
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]apIdentity
	if err := json.Unmarshal(b, &saved); err != nil || saved[ap.ID].NativeChecksum.Region != 7 {
		t.Fatal("region source was not durable", err)
	}
	m.mu.Lock()
	m.invalidateMasterPolicyLocked(ap.ID)
	m.mu.Unlock()
	if err := m.retainNativeRegion(ap, 0, 9); err == nil || m.identities[ap.ID].NativeChecksum.Region != 7 {
		t.Fatal("old epoch changed the retained region", err)
	}
}
