package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/vendorbackup"
)

func privateValues(f *deferredAP, kind uint16) [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]byte
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x25 {
				if value, ok := privateEnvelopeValue(el.Value, kind); ok {
					out = append(out, append([]byte{}, value...))
				}
			}
		}
	}
	return out
}

func TestAPLogAndTelnetMasterValuesMatchOriginalSenders(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-management-services-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Logs []struct {
			Enabled, Remote, Recipient bool
			IP                         string
			SubmissionFailed           bool `json:"submission_failed"`
			Wire                       []string
		}
		Telnets []struct {
			Enabled, Local, Recipient bool
			SubmissionFailed          bool `json:"submission_failed"`
			Wire                      []string
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Logs) != 32 || len(evidence.Telnets) != 16 {
		t.Fatal(err)
	}
	for _, row := range evidence.Logs {
		if !row.Recipient || row.SubmissionFailed {
			continue
		}
		m, _, f, ap, cfg := sendTimingFixture(t)
		ap.GeneralCapabilities[0] |= 1 << 29
		cfg.APLog = &APLogConfig{Enabled: row.Enabled, Level: 2, RemoteEnabled: row.Remote, RemoteLevel: 6, RemoteServer: row.IP, Interval: 37}
		m.mu.Lock()
		m.known[ap.ID], m.config = ap, cfg
		m.mu.Unlock()
		if err = m.applyAPManagement(context.Background(), ap, cfg); err != nil {
			t.Fatal(err)
		}
		checksumReceiptBarrier(t, m, ap)
		waitManagementReceipts(t, m, ap)
		got := privateValues(f, 0x60)
		if len(got) != 1 || hex.EncodeToString(got[0]) != row.Wire[0] {
			t.Fatal("native AP log bytes differ", got, row)
		}
	}
	for _, row := range evidence.Telnets {
		if !row.Recipient || row.SubmissionFailed {
			continue
		}
		m, _, f, ap, cfg := sendTimingFixture(t)
		ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<5)
		cfg.Telnet = &APTelnetConfig{Enabled: row.Enabled, Port: 2323}
		cfg.APDefaults.TelnetEnabled = clonePtr(&row.Local)
		m.mu.Lock()
		m.known[ap.ID], m.config = ap, cfg
		m.mu.Unlock()
		if err = m.applyAPManagement(context.Background(), ap, cfg); err != nil {
			t.Fatal(err)
		}
		checksumReceiptBarrier(t, m, ap)
		waitManagementReceipts(t, m, ap)
		got := privateValues(f, 0x9f)
		if len(got) != 1 || hex.EncodeToString(got[0]) != row.Wire[0] {
			t.Fatal("native telnet master bytes differ", got, row)
		}
	}
}

func TestAPLogRejectDoesNotTruncateManagementTailOrRepeatOnPoll(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25 | 1<<29, 0, 1<<1 | 1<<5 | 1<<7}
	region := uint8(1)
	on := true
	cfg.APDefaults.LAG = &APLAG{Enabled: true, Mode: 1, Ports: []uint8{1, 2}}
	cfg.APDefaults.RegionCode = &region
	cfg.APDefaults.TelnetEnabled = &on
	cfg.Telnet = &APTelnetConfig{Enabled: true, Port: 2323}
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0x60, 1
	f.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	want := []uint16{5, 0x3c, 0xc, 0x17, 0x60, 0xa3, 0x9f, 0x98}
	if got := sendTimingEvents(f); !reflect.DeepEqual(got, want) {
		t.Fatal("management callback was truncated/reordered", got)
	}
	m.mu.Lock()
	state := m.status[ap.ID+"/ap-settings"]
	state.At = time.Now().Add(-time.Hour)
	m.status[ap.ID+"/ap-settings"] = state
	m.mu.Unlock()
	if state.State != "rejected" {
		t.Fatal(state)
	}
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	if got := sendTimingEvents(f); !reflect.DeepEqual(got, want) {
		t.Fatal("poll retried old log rejection", got)
	}
}

func TestAPManagementGlobalEditsAreIndependentAndKeepTelnetPhases(t *testing.T) {
	m, e := testController(t)
	var aps []cweng.APStatus
	var fakes []*deferredAP
	on, off := true, false
	m.mu.Lock()
	cfg := m.config
	cfg.Telnet = &APTelnetConfig{Port: 23}
	m.mu.Unlock()
	for i := 0; i < 2; i++ {
		f, ap := newDeferredAP(t, e)
		ap.GeneralCapabilities = []uint32{1 << 29, 0, 1 << 5}
		m.mu.Lock()
		m.known[ap.ID] = ap
		m.mu.Unlock()
		cfg.APProfiles = append(cfg.APProfiles, APProfile{AP: ap.ID, Options: APOptions{TelnetEnabled: clonePtr(&on)}})
		aps = append(aps, ap)
		fakes = append(fakes, f)
	}
	m.mu.Lock()
	if err := m.saveManagement(cfg); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	cfg = m.config
	m.mu.Unlock()
	for i, ap := range aps {
		if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
			t.Fatal(err)
		}
		checksumReceiptBarrier(t, m, ap)
		waitManagementReceipts(t, m, ap)
		fakes[i].mu.Lock()
		fakes[i].packets = nil
		fakes[i].mu.Unlock()
	}
	m.mu.Lock()
	generation := m.configurationGeneration
	flights := []*runtimeControlSubmission{m.runtimeControls[aps[0].ID+"/ap-settings"], m.runtimeControls[aps[1].ID+"/ap-settings"]}
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, fakes[0])
	response := callManagement(t, m, "POST", "ap-telnet-settings", APTelnetConfig{Enabled: true, Port: 2323})
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	first := waitMasterRFPacket(t, entered)
	// The second AP's two phases are not stalled on the first AP's ACK.
	checksumReceiptBarrier(t, m, aps[1])
	if got := privateValues(fakes[1], 0x9f); !reflect.DeepEqual(got, [][]byte{{1, 0, 23}, {1, 9, 19}}) {
		t.Fatal("enable/port phases differ", got)
	}
	releaseRFResult(t, fakes[0], first, 1)
	checksumReceiptBarrier(t, m, aps[0])
	response = callManagement(t, m, "POST", "ap-log-settings", APLogConfig{Enabled: true, Level: 6, RemoteLevel: 0})
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	for i, ap := range aps {
		checksumReceiptBarrier(t, m, ap)
		if got := privateValues(fakes[i], 0x60); len(got) != 1 || got[0][1] != 6 || len(got[0]) != 13 {
			t.Fatal("log edit missed receiver", got)
		}
	}
	m.mu.Lock()
	unchanged := m.configurationGeneration == generation && m.runtimeControls[aps[0].ID+"/ap-settings"] == flights[0] && m.runtimeControls[aps[1].ID+"/ap-settings"] == flights[1]
	m.mu.Unlock()
	if !unchanged {
		t.Fatal("independent globals revoked master work")
	}
	for _, f := range fakes {
		for _, kind := range sendTimingEvents(f) {
			if kind != 0x60 && kind != 0x9f {
				t.Fatal("global edit replayed base/RF/checksum", sendTimingEvents(f))
			}
		}
	}
	// A local OFF is a separate direct producer; subsequent global changes
	// only target entries whose stored local bit is ON.
	response = callManagement(t, m, "POST", "aps/"+aps[0].ID+"/settings", APProfile{Options: APOptions{TelnetEnabled: &off}})
	if response.Code != 202 {
		t.Fatal(response.Code, response.Body.String())
	}
	checksumReceiptBarrier(t, m, aps[0])
	before := len(privateValues(fakes[0], 0x9f))
	response = callManagement(t, m, "POST", "ap-telnet-settings", APTelnetConfig{Enabled: false, Port: 2323})
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	for _, ap := range aps {
		checksumReceiptBarrier(t, m, ap)
	}
	if len(privateValues(fakes[0], 0x9f)) != before {
		t.Fatal("global update sent to locally disabled AP")
	}
}

func TestManagementMasterReadsLatestGlobalsAfterIndependentEdit(t *testing.T) {
	m, _, f, ap, old := sendTimingFixture(t)
	ap.GeneralCapabilities[0] |= 1 << 29
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	if response := callManagement(t, m, "POST", "ap-log-settings", APLogConfig{Enabled: true, Level: 7}); response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	checksumReceiptBarrier(t, m, ap)
	if err := m.applyAPManagement(context.Background(), ap, old); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	values := privateValues(f, 0x60)
	if len(values) != 2 || values[0][1] != 7 || values[1][1] != 7 {
		t.Fatal("old worker snapshot reverted live global DB", values)
	}
}

func TestVendorManagementGlobalsAndLocalTelnetArePreserved(t *testing.T) {
	a := &vendorbackup.Archive{UCI: map[string][]vendorbackup.Section{}}
	for module, input := range map[string]string{
		"apmng_set": "config settings 'settings'\n option sub_proxy_enable 'on'\n option sub_proxy_uri '/ap/proxy'\n option sub_proxy_protocol 'http'\n option sub_proxy_url_max_len '1025'\nconfig aplog 'aplog_setting'\n option ac_log_switch 'off'\n option ac_log_level '2'\n option remote_server_switch 'on'\n option remote_log_level '6'\n option remote_server '2001:db8::2'\n option remote_report_interval '37'\n",
		"diagnose":  "config settings 'settings'\n option enable 'on'\n option telnet_port '2323'\n",
		"ngx_proxy": "config settings 'main'\n option http_port '11080'\n",
	} {
		sections, err := vendorbackup.ParseUCI(input)
		if err != nil {
			t.Fatal(err)
		}
		a.UCI[module] = sections
	}
	cfg := Config{}
	report := VendorImportReport{}
	if err := convertVendorGlobals(a, &cfg, &report, -1); err != nil {
		t.Fatal(err)
	}
	if cfg.APLog == nil || cfg.APLog.Level != 4 || !cfg.APLog.RemoteEnabled || cfg.APLog.RemoteServer != "2001:db8::2" || cfg.Telnet == nil || cfg.Telnet.Port != 2323 || cfg.APProxy == nil || cfg.APProxy.Port != 11080 {
		t.Fatal("lost original management globals", cfg.APLog, cfg.Telnet, cfg.APProxy)
	}
	sections, _ := vendorbackup.ParseUCI("config settings 'settings'\n option enable 'off'\n option telnet_port 'default'\n")
	a.UCI["diagnose"] = sections
	if err := convertVendorGlobals(a, &cfg, &report, -1); err != nil || cfg.Telnet.Port != 0 {
		t.Fatal("native default port became explicit23", cfg.Telnet, err)
	}
	row := vendorRow{data: map[string]string{"telnet_status": "1"}, used: map[string]bool{}, nulls: map[string]bool{}}
	o, err := vendorAPOptions(row)
	if err != nil || o.TelnetEnabled == nil || !*o.TelnetEnabled || !row.used["telnet_status"] {
		t.Fatal(o, err)
	}
}

func TestAPTelnetActionPersistsAcceptedDBBitAndUsesConfiguredPort(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		var caps []byte
		for _, v := range []uint32{0, 0, 1 << 5} {
			caps = capwap.AppendUint32BE(caps, v)
		}
		p.Elements = append(p.Elements, capwap.Element{Type: 0x32, Value: caps})
	})
	m.mu.Lock()
	next := m.config
	next.Telnet = &APTelnetConfig{Port: 2323}
	err := m.saveManagement(next)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	response := callManagement(t, m, "POST", "aps/"+ap.ID+"/action", map[string]string{"action": "telnet"})
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	active := m.currentAPTelnetLocked(m.config, ap)
	persisted := configuredAPTelnet(m.config, ap)
	m.mu.Unlock()
	if !active || !persisted {
		t.Fatal("accepted action did not update native DB/SQL configuration")
	}
	response = callManagement(t, m, "POST", "ap-telnet-settings", APTelnetConfig{Enabled: true, Port: 2323})
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	checksumReceiptBarrier(t, m, ap)
	if err = m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	response = callManagement(t, m, "POST", "aps/"+ap.ID+"/action", map[string]string{"action": "telnet-off"})
	if response.Code != 202 {
		t.Fatal(response.Body.String())
	}
	checksumReceiptBarrier(t, m, ap)
	if got := privateValues(f, 0x9f); !reflect.DeepEqual(got, [][]byte{{1, 9, 19}, {1, 9, 19}, {1, 9, 19}, {0, 9, 19}}) {
		t.Fatal("runtime bit/global/master sequence differs", got)
	}
	b, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err = json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	if configuredAPTelnet(stored, ap) {
		t.Fatal("accepted OFF did not update restart configuration")
	}
}

func TestAPTelnetActionMemoryAndSQLBranchesMatchOriginal(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-telnet-actions-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Enabled, Master  bool
			State            int
			SubmissionFailed bool `json:"submission_failed"`
			Result           uint32
			SQL              []string
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 24 {
		t.Fatal(err)
	}
	for _, row := range evidence.Rows {
		m, _, f, ap, cfg := sendTimingFixture(t)
		ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<5)
		ap.Online = row.State != 0
		ap.MultiLinkSet = true
		ap.MultiLink = 0
		if row.Master {
			ap.MultiLink = 1
		}
		if row.SubmissionFailed && ap.ConfigurationActive() {
			ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
		}
		m.mu.Lock()
		m.known[ap.ID], m.config = ap, cfg
		_, deliveries, callErr := m.setTelnetActionLocked(ap.ID, row.Enabled)
		flag := m.currentAPTelnetLocked(m.config, ap)
		stored := configuredAPTelnet(m.config, ap)
		m.mu.Unlock()
		for _, delivery := range deliveries {
			m.observeRuntimeControl(delivery)
		}
		if (callErr != nil) != (row.Result != 0) || flag != row.Enabled || stored != (len(row.SQL) > 0 && row.Enabled) {
			t.Fatal("native action memory/SQL split differs", row, callErr, flag, stored)
		}
		if len(deliveries) > 0 {
			checksumReceiptBarrier(t, m, ap)
		}
		if len(privateValues(f, 0x9f)) != len(deliveries) {
			t.Fatal("action produced unexpected AP request", row)
		}
	}
}

func TestAPTelnetActionPeerFailureDoesNotPersistEarlierAcceptedTarget(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	_, peer := newDeferredAP(t, e)
	ap.EntryID, peer.EntryID = 10, 11
	ap.HDAPPeerID = clonePtr(&peer.EntryID)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<5)
	peer.GeneralCapabilities = ap.GeneralCapabilities
	peer.ConnectedAt = peer.ConnectedAt.Add(time.Hour)
	m.mu.Lock()
	m.known[ap.ID], m.known[peer.ID], m.config = ap, peer, cfg
	_, deliveries, err := m.setTelnetActionLocked(ap.ID, true)
	firstBit, secondBit := m.currentAPTelnetLocked(m.config, ap), m.currentAPTelnetLocked(m.config, peer)
	persisted := configuredAPTelnet(m.config, ap) || configuredAPTelnet(m.config, peer)
	m.mu.Unlock()
	for _, delivery := range deliveries {
		m.observeRuntimeControl(delivery)
	}
	if err == nil || len(deliveries) != 1 || !firstBit || !secondBit || persisted {
		t.Fatal("peer failure crossed native pre-SQL boundary", err, len(deliveries), firstBit, secondBit, persisted)
	}
	checksumReceiptBarrier(t, m, ap)
	if len(privateValues(f, 0x9f)) != 1 {
		t.Fatal("earlier accepted target was canceled")
	}
}

func TestAPTelnetActionDoesNotTurnNewProfileIntoRFEditDuringRRM(t *testing.T) {
	m, _, _, ap, _ := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<5)
	m.mu.Lock()
	m.known[ap.ID] = ap
	if err := m.saveManagement(m.config); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	before, generation := wirelessConfigKey(m.config), m.configurationGeneration
	m.rrmJobs["running"] = RRMJob{State: "collecting"}
	_, deliveries, err := m.setTelnetActionLocked(ap.ID, true)
	unchanged := wirelessConfigKey(m.config) == before && m.configurationGeneration == generation
	m.mu.Unlock()
	for _, delivery := range deliveries {
		m.observeRuntimeControl(delivery)
	}
	if err != nil || !unchanged {
		t.Fatal("telnet-only profile conflicted with RF/RRM work", err, unchanged)
	}
}
