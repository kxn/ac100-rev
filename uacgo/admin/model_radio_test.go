package admin

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"uacgo/cweng"
)

func readModelRadioEvidence(t *testing.T, out any) {
	t.Helper()
	b, err := os.ReadFile("../../docs/model-radio-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

func modelRadioJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func modelTestBand(band int) string {
	if band == 0 {
		return "2.4 GHz"
	}
	if band == 1 {
		return "5 GHz"
	}
	return "6 GHz"
}

func TestModelRadioEnableSelectionMatchesOriginalInstructions(t *testing.T) {
	var evidence struct {
		Rows []struct {
			Role          uint8
			Parent        []int   `json:"parent_bands"`
			ParentEnabled []int   `json:"parent_enabled"`
			Target        []int   `json:"target_bands"`
			Calls         [][]int `json:"calls"`
		} `json:"reset_selection"`
	}
	readModelRadioEvidence(t, &evidence)
	if len(evidence.Rows) != 240 {
		t.Fatal("missing native RF selection cases")
	}
	for _, row := range evidence.Rows {
		var parent, target []cweng.RadioCapability
		enabled := map[uint8]bool{}
		for i, band := range row.Parent {
			parent = append(parent, cweng.RadioCapability{RadioID: uint8(i + 1), Band: modelTestBand(band)})
			enabled[uint8(i+1)] = row.ParentEnabled[i] != 0
		}
		for i, band := range row.Target {
			target = append(target, cweng.RadioCapability{RadioID: uint8(i + 1), Band: modelTestBand(band)})
		}
		if !nativeWLANChildRole(row.Role) {
			parent = nil
		}
		got := modelRadioEnables(target, parent, enabled)
		for _, call := range row.Calls {
			if got[uint8(call[1])] != (call[3] != 0) {
				t.Fatal(row, call, got)
			}
		}
	}
}

func TestModelRadioDefaultsMatchOriginalCommonWrites(t *testing.T) {
	var evidence struct {
		Rows []struct {
			Band, AC, AX, BE, Enabled, Bandwidth, HDAP int
			Raw                                        string
		} `json:"common_defaults"`
	}
	readModelRadioEvidence(t, &evidence)
	if len(evidence.Rows) != 144 {
		t.Fatal("missing original common initialization vectors")
	}
	for _, row := range evidence.Rows {
		b, err := hex.DecodeString(row.Raw)
		if err != nil {
			t.Fatal(err)
		}
		c := cweng.RadioCapability{RadioID: 1, Band: modelTestBand(row.Band), MaxClients: 64, MinPower: 3, MaxPower: 24, DefaultBandwidth: &row.Bandwidth, SupportAC: row.AC != 0, SupportAX: row.AX != 0, SupportBE: row.BE != 0, Modes: []int{6}, Bandwidths: []int{0, 1, 2}}
		if row.Band == 1 {
			c.Modes = []int{7}
			if c.SupportAC {
				c.Modes = append(c.Modes, 9)
			}
		}
		if c.SupportAX {
			c.Modes = append(c.Modes, 10+row.Band)
		}
		if c.SupportBE {
			c.Modes = append(c.Modes, 12+row.Band)
		}
		slices.Reverse(c.Modes) // native mode selection is by feature priority
		ap := cweng.APStatus{ID: "synthetic", HDAPModel: row.HDAP != 0, GeneralCapabilities: []uint32{1 << 9}, RadioLinkage: &cweng.RadioLinkage{DefaultChannels: []byte{11}, DefaultBandwidths: []byte{1}}}
		r := modelResetRadio(ap, c, row.Enabled != 0, RadioSetting{})
		a := r.Advanced
		if got := nativeRadioAXBytes(*a); got != [8]byte(b[0x2e:0x36]) {
			t.Fatal("model reset resolved AX bytes before Join/master", got, b[0x2e:0x36])
		}
		if a.Mode != int(b[5]) || a.Bandwidth != int(b[6]) || *r.Enabled != (b[0x44] != 0) || *r.Channel != 0 || *r.PowerLevel != int(b[0x15]) || a.MaxClients != int(binary.BigEndian.Uint16(b[0x16:])) || a.Beacon != int(binary.BigEndian.Uint16(b[0x1c:])) || a.DTIM != int(b[0x22]) || a.WMM != (b[0x24] != 0) || a.ShortGI != (b[0x23] != 0) || a.BroadcastProbe != (b[0x26] != 0) {
			t.Fatal("common reset differs from original writes", row, r)
		}
		if a.Fragmentation != int(binary.BigEndian.Uint16(b[0x1a:])) || a.RTS != int(binary.BigEndian.Uint16(b[0x20:])) || a.DCS.Interval != int(binary.BigEndian.Uint16(b[0xc:])) || a.DCS.Occupancy != int(binary.BigEndian.Uint16(b[0xe:])) || a.DCS.Tolerance != int(binary.BigEndian.Uint16(b[0x12:])) {
			t.Fatal("timing/DCS reset differs from original writes", row, a)
		}
	}
}

func TestModelRadioJoinResetsOverridesAndRetainsIndependentEDCA(t *testing.T) {
	m, root, child, _ := refreshFixture(t)
	on, off, channel := true, false, 11
	old := m.known[child]
	a := defaultRadioAdvanced(old.Capabilities[0])
	a.Beacon, a.DTIM, a.ShortGI = 777, 9, false
	m.config.Radios = []RadioSetting{{AP: child, Radio: 1, Enabled: &on, Channel: &channel, Advanced: &a}, {AP: root, Radio: 1, Enabled: &off}}
	rowBefore, _ := json.Marshal(m.config.Radios)
	ap := old
	ap.ModelID++
	ap.Encapsulated = false
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	r := radioByHDAPTest(t, m.config, ap, 1)
	if r.Advanced.Beacon != 100 || r.Advanced.DTIM != 1 || !r.Advanced.ShortGI || *r.Enabled || *r.Channel != 0 {
		t.Fatal("old RF override survived model initialization", r)
	}
	if *m.config.Radios[1].Enabled || !reflect.DeepEqual(m.known[child], old) {
		t.Fatal("reset changed source RF or published Join observations early")
	}
	if string(rowBefore) == string(modelRadioJSON(t, m.config.Radios)) {
		t.Fatal("reset did not change controller RF rows")
	}
	version := m.config.Version
	m.observeAPState(ap)
	if m.config.Version != version {
		t.Fatal("final state repeated the model initialization")
	}
	// EDCA is outside init_comPara's block, so verify it independently of
	// the profile/capability paths exercised by this Join fixture.
	previous := RadioSetting{Advanced: &RadioAdvanced{EDCA: &EDCAConfig{Enabled: true, Queues: defaultEDCAQueues()}}}
	ap.GeneralCapabilities = []uint32{0, 1 << (61 - 32)}
	r = modelResetRadio(ap, ap.Capabilities[0], true, previous)
	if !reflect.DeepEqual(r.Advanced.EDCA, previous.Advanced.EDCA) || r.Advanced.EDCA == previous.Advanced.EDCA {
		t.Fatal("reset erased/aliased the independent EDCA profile")
	}
}

func TestModelRadioJoinUsesNewCapabilitiesAndIsAtomic(t *testing.T) {
	m, _, child, _ := refreshFixture(t)
	old := m.known[child]
	ap := old
	ap.ModelID++
	ap.Encapsulated = false
	ap.Capabilities = append([]cweng.RadioCapability{}, ap.Capabilities...)
	ap.Capabilities[0].SupportAX, ap.Capabilities[0].Modes = true, []int{6, 10}
	path := m.path
	m.path = t.TempDir()
	before := modelRadioJSON(t, m.config)
	if err := m.registerAPJoin(ap, false); err == nil {
		t.Fatal("expected failed save")
	}
	if string(before) != string(modelRadioJSON(t, m.config)) || !reflect.DeepEqual(m.known[child], old) {
		t.Fatal("failed reset published RF rows or new capabilities")
	}
	m.path = path
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal("new radio mode was validated against stale capabilities", err)
	}
	if r := radioByHDAPTest(t, m.config, ap, 1); r.Advanced.Mode != 10 {
		t.Fatal("old model mode survived reset", r)
	}
	restarted, _ := meshRestoreManager(t, filepath.Dir(path))
	if r := radioByHDAPTest(t, restarted.config, ap, 1); r.Advanced.Mode != 10 {
		t.Fatal("reset RF rows were not durable")
	}
}

func TestModelRadioMissingRecordStopsAndClearsOnlyResetRetainedRows(t *testing.T) {
	m, _, child, _ := refreshFixture(t)
	old := m.known[child]
	old.Capabilities, old.Radios = old.Capabilities[:1], 1
	ap := m.known[child]
	ap.ModelID++
	ap.Encapsulated = false
	m.config.MeshRadioState = []MeshRadioState{{AP: child, Radio: 1}, {AP: child, Radio: 2}}
	next := m.config
	if !m.resetModelJoinRadiosLocked(&next, old, ap) {
		t.Fatal("first RD was not reset")
	}
	if len(next.Radios) != 1 || next.Radios[0].Radio != 1 || len(next.MeshRadioState) != 1 || next.MeshRadioState[0].Radio != 2 || len(m.config.MeshRadioState) != 2 {
		t.Fatal("reset passed the missing second RD or mutated its input", next.Radios, next.MeshRadioState)
	}
	ap.HardwareVersion = "unresolved-hardware"
	unchanged := m.config
	if m.resetModelJoinRadiosLocked(&unchanged, old, ap) || !reflect.DeepEqual(unchanged.Radios, m.config.Radios) {
		t.Fatal("unresolved old HW/FW view borrowed the current report")
	}
}

func TestJoinFirmwareIDIsPersistedInInventoryBeforeRun(t *testing.T) {
	m, e := testController(t)
	dir := t.TempDir()
	base := []byte(`{"ap_list":[],"multi_ap_list":[]}`)
	if err := os.WriteFile(filepath.Join(dir, "apdb.json"), base, 0600); err != nil {
		t.Fatal(err)
	}
	cache := []byte(`{"ap_item_list":[{"id":123,"fwid_list":[{"fwid":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","ap_index":0},{"fwid":"BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB","ap_index":1}],"ap_list":[{"id":123,"ap_name":"Example-AX","hardware_id":"device-hw","is_mesh_device":true,"models":[{"hwver":"1.0","radios":{"5.0G_1":{"max_ssid":8,"max_stations":100,"max_tx_power":27,"min_tx_power":5,"support_11ax":true}}}]},{"id":123,"ap_name":"Example-BE","hardware_id":"device-hw","is_mesh_device":true,"models":[{"hwver":"1.0","radios":{"5.0G_1":{"max_ssid":8,"max_stations":100,"max_tx_power":27,"min_tx_power":5,"support_11be":true}}}]}]}]}`)
	if err := os.WriteFile(filepath.Join(dir, "apdb-nego.json"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := cweng.LoadAPDB(filepath.Join(dir, "apdb.json"))
	if err != nil {
		t.Fatal(err)
	}
	e.UseAPDB(db)
	mac := "02:00:00:00:00:77"
	newFW := "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	entry := &cweng.APEntry{MAC: mac, ModelID: 123, HardwareID: "device-hw", HardwareVersion: "1.0", FirmwareID: newFW, BlockedFirmware: []string{"blocked-fw"}}
	if err := m.UpsertAP(entry, func(first bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if row := m.identities[mac]; row.FirmwareID != newFW || len(row.BlockedFirmware) != 1 || row.BlockedFirmware[0] != "blocked-fw" {
		t.Fatal("Join FirmwareID not persisted with inventory allocation", row)
	}
	restored, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	if row := restored.identities[mac]; row.FirmwareID != newFW {
		t.Fatal("restart lost Join FirmwareID inventory", row)
	}
	got := restored.known[mac]
	if got.FirmwareID != newFW {
		t.Fatal("restart before RUN did not expose Join FirmwareID to model views", got.FirmwareID)
	}
	if len(got.BlockedFirmware) != 1 || got.BlockedFirmware[0] != "blocked-fw" {
		t.Fatal("restart lost blocked firmware list", got.BlockedFirmware)
	}
	view, ok := restored.engine.ModelRadioView(got, got.HardwareVersion, got.FirmwareID)
	if !ok || len(view.Capabilities) != 1 || !view.Capabilities[0].SupportBE {
		t.Fatal("ModelRadioView did not use persisted Join FirmwareID", view, ok)
	}
}
