package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func axReport(raw [8]byte) *cweng.RadioFeatureDefaults {
	return &cweng.RadioFeatureDefaults{DownlinkMUMIMO: raw[0], UplinkMUMIMO: raw[1], DownlinkOFDMA: raw[2], UplinkOFDMA: raw[3], TWT: raw[4], GI: int8(raw[5]), Enable6G: raw[6], PSC6G: raw[7]}
}

func axCapabilities(mask byte) []cweng.RadioCapability {
	features := map[string]bool{}
	for i, name := range nativeAXNames[:5] {
		features[name] = mask&(1<<i) != 0
	}
	features["enable_6g"] = mask&32 != 0
	c := cweng.RadioCapability{RadioID: 1, Band: "2.4 GHz", MaxClients: 64, MinPower: 1, MaxPower: 24, MaxSSID: 8, Features: features, ControlFeatures: features, Modes: []int{6, 10}, Bandwidths: []int{0, 1, 2}, Channels: []int{1, 6, 11}}
	second := c
	second.RadioID, second.Features = 2, map[string]bool{} // AP-wide bitmap is always radio1's.
	return []cweng.RadioCapability{c, second}
}

func unsetAXRadio(c cweng.RadioCapability) RadioAdvanced {
	return withNativeRadioAXBytes(defaultRadioAdvanced(c), [8]byte{255, 255, 255, 255, 255, 255, 255, 255})
}

func readAXEvidence(t *testing.T, out any) {
	t.Helper()
	b, err := os.ReadFile("../../docs/native-radio-ax-state-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

func TestNativeAXTransitionsMatchOriginalInstructions(t *testing.T) {
	var evidence struct {
		Rows []struct {
			Mask            byte
			Initial, Report [8]byte
			Steps           []struct {
				Phase  string
				Raw    [8]byte
				Notify bool
			}
		}
	}
	readAXEvidence(t, &evidence)
	if len(evidence.Rows) != 1152 {
		t.Fatal("incomplete original AX transition sequences", len(evidence.Rows))
	}
	for _, row := range evidence.Rows {
		a := withNativeRadioAXBytes(RadioAdvanced{}, row.Initial)
		for _, step := range row.Steps {
			var report *cweng.RadioFeatureDefaults
			if step.Phase == "join" {
				report = axReport(row.Report)
			}
			got, notify := transitionNativeRadioAX(a, row.Mask, report, step.Phase == "master")
			if nativeRadioAXBytes(got) != step.Raw || notify != step.Notify {
				t.Fatal("AX bytes/update2 differ from original", row, step, nativeRadioAXBytes(got), notify)
			}
			a = got
		}
	}
}

func TestNativeAXRestartBytesMatchOriginalSQLWriteAndRestore(t *testing.T) {
	var evidence struct {
		Rows []struct{ Initial, Restored [8]byte } `json:"persistence"`
	}
	readAXEvidence(t, &evidence)
	if len(evidence.Rows) != 256 {
		t.Fatal("missing native SQL write/restore vectors")
	}
	for _, row := range evidence.Rows {
		if got := restoredNativeRadioAX(row.Initial); got != row.Restored {
			t.Fatal("native durable AX bytes differ", row, got)
		}
	}
}

func TestNativeAXControllerRestartAndBackupRestoreNormalizeOnlyAtLoad(t *testing.T) {
	m, _, _ := axManagerFixture(t)
	raw := [8]byte{2, 254, 255, 128, 1, 255, 0, 127}
	a := withNativeRadioAXBytes(*m.config.Radios[0].Advanced, raw)
	next := m.config
	next.Radios = []RadioSetting{{AP: m.config.Radios[0].AP, Radio: 1, Advanced: &a}}
	m.mu.Lock()
	err := m.saveAPEventConfig(next)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != raw {
		t.Fatal("save prematurely normalized live AX state", got)
	}
	e, err := cweng.NewEngine(0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	loaded, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	want := [8]byte{1, 1, 255, 1, 1, 255, 0, 1}
	if got := nativeRadioAXBytes(*loaded.config.Radios[0].Advanced); got != want {
		t.Fatal("startup did not perform native SQL normalization", got)
	}
	backup := hdapConfigurationBackup(t, m)
	target, _ := testController(t)
	if w := callManagement(t, target, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := nativeRadioAXBytes(*target.config.Radios[0].Advanced); got != want {
		t.Fatal("backup restore retained live non-boolean switches", got)
	}
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != raw {
		t.Fatal("restore aliased its source config", got)
	}
	// Every inherited location has the same restart boundary.
	r := RadioSetting{Radio: 1, Advanced: &a}
	all := Config{APDefaults: APOptions{Radios: []RadioSetting{r}}, APProfiles: []APProfile{{Options: APOptions{Radios: []RadioSetting{r}}}}, Templates: []APTemplate{{Options: APOptions{Radios: []RadioSetting{r}}}}, Groups: []APGroup{{Options: APOptions{Radios: []RadioSetting{r}}}}}
	restoreNativeAXState(&all)
	for _, rows := range [][]RadioSetting{all.APDefaults.Radios, all.APProfiles[0].Options.Radios, all.Templates[0].Options.Radios, all.Groups[0].Options.Radios} {
		if nativeRadioAXBytes(*rows[0].Advanced) != want {
			t.Fatal("inherited AX state missed load normalization")
		}
	}
	if nativeRadioAXBytes(a) != raw {
		t.Fatal("normalization mutated shared inherited source")
	}
}

func TestNativeAXJoinAndMasterGatesMatchOriginalCoordinators(t *testing.T) {
	var evidence struct {
		Rows []struct {
			Cap70         bool
			ReportPresent bool    `json:"report_present"`
			Result        *int    `json:"result_code"`
			JoinRaw       [8]byte `json:"join_raw"`
			MasterRaw     [8]byte `json:"master_raw"`
		} `json:"coordinators"`
	}
	readAXEvidence(t, &evidence)
	if len(evidence.Rows) != 24 {
		t.Fatal("missing original Join/master coordinator cases")
	}
	for _, row := range evidence.Rows {
		ap := cweng.APStatus{ID: "ap", Capabilities: axCapabilities(63)}
		if row.Cap70 {
			ap.GeneralCapabilities = []uint32{0, 0, 1 << 6}
		}
		if row.ReportPresent {
			ap.RadioFeatureDefaults = axReport([8]byte{0, 1, 1, 0, 1, 2, 1, 0})
		}
		a := unsetAXRadio(ap.Capabilities[0])
		cfg := Config{Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Advanced: &a}, {AP: ap.ID, Radio: 2, Advanced: &a}}}
		if row.Result == nil || *row.Result == 0 {
			prepareRadioAXState(&cfg, ap, false)
		}
		for _, r := range cfg.Radios {
			if nativeRadioAXBytes(*r.Advanced) != row.JoinRaw {
				t.Fatal("Join gate differs", row, r)
			}
		}
		prepareRadioAXState(&cfg, ap, true)
		for _, r := range cfg.Radios {
			if nativeRadioAXBytes(*r.Advanced) != row.MasterRaw {
				t.Fatal("master fallback differs", row, r)
			}
		}
	}
}

func TestNativeAXJoinFreezesPerAPStateWithoutMutatingSharedTemplates(t *testing.T) {
	ap := cweng.APStatus{ID: "first", GeneralCapabilities: []uint32{0, 0, 1 << 6}, Capabilities: axCapabilities(63)}
	a := unsetAXRadio(ap.Capabilities[0])
	cfg := Config{Templates: []APTemplate{{ID: "shared", Name: "Shared", Options: APOptions{Radios: []RadioSetting{{Radio: 1, Advanced: &a}}}}}, APProfiles: []APProfile{{AP: "first", Template: "shared"}, {AP: "second", Template: "shared"}}}
	before := cloneRadio(cfg.Templates[0].Options.Radios[0])
	ap.RadioFeatureDefaults = axReport([8]byte{0, 1, 1, 0, 1, 2, 1, 0})
	if !prepareRadioAXState(&cfg, ap, false) {
		t.Fatal("Join did not consume b2")
	}
	first := nativeRadioAXBytes(*inheritedRadioSettings(cfg, "first")[0].Advanced)
	ap.ID = "second"
	ap.RadioFeatureDefaults = axReport([8]byte{1, 0, 0, 1, 0, 1, 0, 0})
	if !prepareRadioAXState(&cfg, ap, false) {
		t.Fatal("second AP failed to resolve independent defaults")
	}
	if nativeRadioAXBytes(*inheritedRadioSettings(cfg, "first")[0].Advanced) != first || !reflect.DeepEqual(cfg.Templates[0].Options.Radios[0], before) {
		t.Fatal("AP Join rewrote another AP or its shared template")
	}
	ap.ID = "first"
	if prepareRadioAXState(&cfg, ap, false) {
		t.Fatal("reconnect overwrote concrete settings")
	}
	// Stale stored rows beyond the actual model radio count are not visited.
	putLinkedRadio(&cfg, RadioSetting{AP: "first", Radio: 3, Advanced: &a})
	if prepareRadioAXState(&cfg, ap, true) {
		t.Fatal("master altered an unavailable radio")
	}
	if nativeRadioAXBytes(a) != nativeRadioAXBytes(*before.Advanced) {
		t.Fatal("shared raw array was aliased")
	}
}

func axManagerFixture(t *testing.T) (*Manager, *cweng.Engine, cweng.APStatus) {
	t.Helper()
	m, e := testController(t)
	ap := cweng.APStatus{ID: "02:00:00:00:00:01", ModelID: 7, Online: true, State: "RUN", ConnectedAt: time.Now(), GeneralCapabilities: []uint32{0, 0, 1 << 6}, Capabilities: axCapabilities(63)}
	a := unsetAXRadio(ap.Capabilities[0])
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.config.Radios = []RadioSetting{{AP: ap.ID, Radio: 1, Advanced: &a}}
	m.config.APProfiles = []APProfile{{AP: ap.ID}}
	m.mu.Unlock()
	return m, e, ap
}

func TestNativeAXJoinMasterPersistenceAndReconnect(t *testing.T) {
	m, _, ap := axManagerFixture(t)
	ap.RadioFeatureDefaults = axReport([8]byte{0, 255, 1, 255, 255, 2, 1, 0})
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != [8]byte{0, 255, 1, 255, 255, 2, 1, 0} {
		t.Fatal("Join prematurely ran master fallback", got)
	}
	m.masterTimeSyncNeeded(ap)
	want := [8]byte{0, 1, 1, 0, 0, 2, 1, 0}
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != want {
		t.Fatal("master did not retain explicit Join values", got)
	}
	version := m.config.Version
	m.masterTimeSyncNeeded(ap)
	if m.config.Version != version {
		t.Fatal("duplicate master created another config edit")
	}
	// A later connection reports opposite defaults. Native DB values persist.
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Second)
	ap.RadioFeatureDefaults = axReport([8]byte{1, 0, 0, 1, 1, 1, 0, 0})
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if got := nativeRadioAXBytes(*saved.Radios[0].Advanced); got != want {
		t.Fatal("persist/reconnect changed resolved bytes", got)
	}
	if version != m.config.Version {
		t.Fatal("unchanged reconnect saved another config")
	}
}

func TestNativeAXFailedSaveRetriesOnlyMasterAndRejectsStaleEpoch(t *testing.T) {
	m, _, ap := axManagerFixture(t)
	ap.RadioFeatureDefaults = axReport([8]byte{0, 0, 1, 1, 1, 2, 1, 1})
	path := m.path
	m.path = t.TempDir() // A directory cannot be atomically replaced by config JSON.
	before, _ := json.Marshal(m.config)
	if err := m.registerAPJoin(ap, false); err == nil {
		t.Fatal("missing durable Join failure")
	}
	after, _ := json.Marshal(m.config)
	if !bytes.Equal(before, after) {
		t.Fatal("failed Join mutated published RF data")
	}
	old, _, _ := m.masterPolicyContext(context.Background(), ap)
	m.masterTimeSyncNeeded(ap)
	ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
	if m.ensureRadioAXState(ctx, ap) {
		t.Fatal("failed durable master allowed RF commit")
	}
	m.path = path
	if m.ensureRadioAXState(old, ap) {
		t.Fatal("old master epoch was accepted")
	}
	if m.ensureRadioAXState(ctx, ap) {
		t.Fatal("new durable update let an old config snapshot proceed")
	}
	want := [8]byte{1, 1, 0, 0, 0, 255, 255, 255}
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != want {
		t.Fatal("retry replayed cached Join defaults or invented GI/6G fallback", got)
	}
	ctx, _, _ = m.masterPolicyContext(context.Background(), ap)
	if !m.ensureRadioAXState(ctx, ap) {
		t.Fatal("settled master did not converge")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if got := nativeRadioAXBytes(*saved.Radios[0].Advanced); got != want {
		t.Fatal("unset bytes lost across JSON", got)
	}
}

func TestNativeAXPollingAndMasterDoNotReplayJoinReport(t *testing.T) {
	m, _, ap := axManagerFixture(t)
	ap.RadioFeatureDefaults = axReport([8]byte{0, 0, 1, 1, 1, 2, 1, 1})
	m.observeAPState(ap)
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != [8]byte{255, 255, 255, 255, 255, 255, 255, 255} {
		t.Fatal("state observation replayed Join listener", got)
	}
	// Native master does not use the general70 gate of the Join listener.
	ap.GeneralCapabilities = nil
	for i := range ap.Capabilities {
		ap.Capabilities[i].ControlFeatures = map[string]bool{}
	}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	m.masterTimeSyncNeeded(ap)
	if got := nativeRadioAXBytes(*m.config.Radios[0].Advanced); got != [8]byte{1, 1, 0, 0, 0, 255, 255, 255} {
		t.Fatal("master incorrectly consumed b2 or gated its DB fallback on general70", got)
	}
}

func TestNativeAXExplicitEditorClearsUnsetAndScalarEditRetainsIt(t *testing.T) {
	m, _, ap := axManagerFixture(t)
	channel := 6
	r := RadioSetting{AP: ap.ID, Radio: 1, Channel: &channel}
	call := func() {
		b, _ := json.Marshal(r)
		w := httptest.NewRecorder()
		m.saveRadioHTTP(w, httptest.NewRequest("POST", "/api/radios", bytes.NewReader(b)))
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	call()
	if m.config.Radios[0].Advanced.NativeAXState == nil {
		t.Fatal("channel-only edit discarded native state")
	}
	r = cloneRadio(m.config.Radios[0])
	r.Advanced.DownlinkMUMIMO = false // Explicit OFF must override an unresolved false view.
	call()
	if m.config.Radios[0].Advanced.NativeAXState != nil {
		t.Fatal("manual settings were shadowed by old native metadata")
	}
	prepareRadioAXState(&m.config, ap, true)
	if m.config.Radios[0].Advanced.DownlinkMUMIMO {
		t.Fatal("master turned explicit OFF back on")
	}
}

func TestNativeAXNewRadiosKeepUnsetUntilTheirCallbackPhase(t *testing.T) {
	ap := cweng.APStatus{ID: "new", GeneralCapabilities: []uint32{0, 0, 1 << 6}, Capabilities: axCapabilities(63)}
	ap.RadioFeatureDefaults = axReport([8]byte{255, 255, 255, 255, 255, 255, 255, 255})
	// Cached per-radio defaults must not bypass the current raw Join packet.
	for i := range ap.Capabilities {
		ap.Capabilities[i].AXDefaults = axReport([8]byte{0, 0, 1, 1, 1, 2, 1, 1})
	}
	cfg := Config{}
	if !prepareRadioAXState(&cfg, ap, false) || len(cfg.Radios) != 2 {
		t.Fatal("missing initial RF records")
	}
	for _, r := range cfg.Radios {
		if nativeRadioAXBytes(*r.Advanced) != [8]byte{255, 255, 255, 255, 255, 255, 255, 255} {
			t.Fatal("new RF resolved defaults too early", r)
		}
	}
	if prepareRadioAXState(&cfg, ap, false) {
		t.Fatal("FF-to-FF report caused repeated config publication")
	}
	if !prepareRadioAXState(&cfg, ap, true) {
		t.Fatal("missing master fallback")
	}
	for _, r := range cfg.Radios {
		if nativeRadioAXBytes(*r.Advanced) != [8]byte{1, 1, 0, 0, 0, 255, 255, 255} {
			t.Fatal("master used cached b2 or defaulted GI/6G", r)
		}
	}
	if prepareRadioAXState(&cfg, ap, true) {
		t.Fatal("settled new radio did not converge")
	}
}

func TestNativeAXRepeatedMasterCallbacksDoNotRepeatRFOrMarkers(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<6)
	ap.Capabilities = axCapabilities(63)[:1]
	a := unsetAXRadio(ap.Capabilities[0])
	cfg.Radios[0].Advanced = &a
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.masterTimeSyncNeeded(ap)
	cfg = m.snapshot()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	version := m.config.Version
	before := len(sendTimingEvents(f))
	for range 20 {
		m.masterTimeSyncNeeded(ap)
		m.reconcileAP(ctx, ap, m.snapshot())
	}
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	for _, typ := range sendTimingEvents(f)[before:] {
		if typ == 0x41 || typ == 8 || typ == 0x404 || typ == 0x406 || typ == 0x416 || typ == 0x400 {
			t.Fatal("settled AX state repeated static RF/WLAN or marker", typ)
		}
	}
	if m.config.Version != version {
		t.Fatal("master callbacks continuously changed AX config")
	}
}

func TestNativeAXWireProjectionDoesNotEnableRawTwoOrUnset(t *testing.T) {
	c := axCapabilities(63)[0]
	ap := cweng.APStatus{GeneralCapabilities: []uint32{0, 0, 1 << 6}}
	a := withNativeRadioAXBytes(defaultRadioAdvanced(c), [8]byte{2, 255, 1, 0, 1, 2, 1, 0})
	found := false
	for _, el := range advancedRadioElements(RadioSetting{Radio: 1, Advanced: &a}, ap, c, defaultRatePolicy()) {
		if el.Type == 0x25 && len(el.Value) > 10 && capwap.Uint16BE(el.Value[6:8]) == 8 {
			// The six-byte AX tail follows the base private8 fields.
			tail := el.Value[len(el.Value)-6:]
			if tail[0] != 4|16|64|128 || tail[1] != 0 {
				t.Fatal("AX wire bitmap differs", tail)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing private8")
	}
	c.ControlFeatures = map[string]bool{}
	p := wireNativeRadioAX(a, c)
	if p.DownlinkOFDMA || p.TWT || p.Enable6G || p.GI != -1 {
		t.Fatal("raw state bypassed control feature mask", p)
	}
	if nativeRadioAXBytes(a) != [8]byte{2, 255, 1, 0, 1, 2, 1, 0} {
		t.Fatal("wire projection rewrote stored raw state")
	}
}
