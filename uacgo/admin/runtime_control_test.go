package admin

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/mobility"
)

func TestStatisticsCacheAndNeighborAgeMatchOriginalConsumers(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-statistics-control-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var e struct {
		Rows []struct {
			Enabled   bool
			Interval  int
			Wire      string
			Age       int  `json:"neighbor_age"`
			Unchanged bool `json:"cache_unchanged_after_roam_db_set"`
		}
	}
	if err = json.Unmarshal(b, &e); err != nil || len(e.Rows) != 16 {
		t.Fatal("missing original registration/cache evidence", err)
	}
	for _, row := range e.Rows {
		p := defaultMobility()
		p.Default.Statistics, p.Default.StatisticsInterval = row.Enabled, row.Interval
		got := reportingControl(Config{Mobility: &p}, "")
		if hex.EncodeToString(got.AssembleValue()) != row.Wire || mobility.NeighborAge(int(got.E)) != time.Duration(row.Age)*time.Second || !row.Unchanged {
			t.Fatal("statistics cache differs from original consumer update", row, got)
		}
	}
}

func TestStatisticsCacheChangesAtControllerStartupNotLiveRoamEdits(t *testing.T) {
	m, e := testController(t)
	p := defaultMobility()
	p.Default.Statistics, p.Default.StatisticsInterval = true, 17
	m.mu.Lock()
	next := m.config
	next.Mobility = &p
	err := m.saveManagement(next)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := New(e, m.clients, filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	m = loaded
	if got := m.statisticsControl(); got.B != 1 || got.E != 17 {
		t.Fatal("startup did not read the saved consumer settings", got)
	}
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{1 << 24}
	m.mu.Lock()
	m.known[ap.ID] = ap
	next = m.config
	p = *next.Mobility
	p.Default.StatisticsInterval = 30
	next.Mobility = &p
	generation := m.configurationGeneration
	err = m.saveManagement(next)
	invalidated := m.configurationGeneration != generation
	m.mu.Unlock()
	if err != nil || invalidated {
		t.Fatal("startup-only setting revoked active callback work", err, invalidated)
	}
	for range 2 {
		m.masterTimeSyncNeeded(ap)
		m.applyReporting(context.Background(), ap, m.snapshot())
		checksumReceiptBarrier(t, m, ap)
	}
	want := capwap.PrivStatisticsControl{A: 1, B: 1, C: 1, D: 120, E: 17, F: 120}.AssembleValue()
	f.mu.Lock()
	var controls [][]byte
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if value, ok := privateEnvelopeValue(el.Value, 0x55); el.Type == 0x25 && ok {
				controls = append(controls, value)
			}
		}
	}
	f.mu.Unlock()
	if len(controls) != 2 || !bytes.Equal(controls[0], want) || !bytes.Equal(controls[1], want) {
		t.Fatal("master callback rebuilt the startup statistics cache", controls)
	}
	restarted, err := New(e, m.clients, filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	if got := restarted.statisticsControl(); got.E != 30 {
		t.Fatal("restart failed to evaluate the newly saved interval", got)
	}
}

func runtimeControlFixture(t *testing.T) (*Manager, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<8)
	cfg.Mobility.Silence = &RoamSilence{Count: 3, Seconds: 30}
	cfg.Mobility.NetworkMode, cfg.Mobility.CurrentMode = 1, 1
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	// Balance is a separate earlier priority100 producer, outside this chain.
	m.applyBalance(context.Background(), ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	return m, f, ap, cfg
}

func runtimeControlOrder(f *deferredAP) []uint16 {
	var out []uint16
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x55 || typ == 0x66 || typ == 0x9d || typ == 0x57 {
			out = append(out, typ)
		}
	}
	return out
}

func TestRuntimeReportingACKDoesNotDelayRoamingSubmission(t *testing.T) {
	m, f, ap, cfg := runtimeControlFixture(t)
	entered, _ := holdInterleaveACK(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	m.applyReporting(ctx, ap, cfg)
	first := waitMasterRFPacket(t, entered)
	if !m.applyMobility(ctx, ap, cfg) {
		t.Fatal("roaming callback was blocked by reporting ACK")
	}
	m.mu.Lock()
	for _, kind := range []string{"reporting", "roaming-mode", "roaming"} {
		flight := m.runtimeControls[ap.ID+"/"+kind]
		if flight == nil || !flight.Submitted {
			m.mu.Unlock()
			t.Fatal("callback did not submit before ACK", kind)
		}
	}
	m.mu.Unlock()
	cancel() // An observer cannot revoke the already accepted native requests.
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
	if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x55, 0x66, 0x9d, 0x57}) {
		t.Fatal("native control submission order changed", got)
	}
}

func TestRuntimeNegativeACKsDoNotRestartCallbacksOrSuppressFollowingControls(t *testing.T) {
	for _, typ := range []uint16{0x55, 0x9d, 0x57} {
		t.Run(hex.EncodeToString([]byte{byte(typ)}), func(t *testing.T) {
			m, f, ap, cfg := runtimeControlFixture(t)
			f.mu.Lock()
			f.rejectPrivate, f.rejectCount = typ, 1
			f.mu.Unlock()
			m.applyReporting(context.Background(), ap, cfg)
			if !m.applyMobility(context.Background(), ap, cfg) {
				t.Fatal("late AP result aborted callback submission")
			}
			checksumReceiptBarrier(t, m, ap)
			m.mu.Lock()
			kind := map[uint16]string{0x55: "reporting", 0x9d: "roaming-mode", 0x57: "roaming"}[typ]
			state := m.status[ap.ID+"/"+kind]
			state.At = time.Now().Add(-24 * time.Hour)
			m.status[ap.ID+"/"+kind] = state
			m.mu.Unlock()
			if state.State != "rejected" {
				t.Fatal("physical AP rejection lost", state)
			}
			m.applyReporting(context.Background(), ap, cfg)
			m.applyMobility(context.Background(), ap, cfg)
			checksumReceiptBarrier(t, m, ap)
			if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x55, 0x66, 0x9d, 0x57}) {
				t.Fatal("negative ACK introduced a business retry or truncated callbacks", got)
			}
		})
	}
}

func TestRuntimeAcceptedControlsSurviveSameMasterResyncTail(t *testing.T) {
	m, f, ap, cfg := runtimeControlFixture(t)
	m.masterTimeSyncNeeded(ap)
	m.applyBalance(context.Background(), ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	entered, _ := holdInterleaveACK(t, f)
	m.applyReporting(context.Background(), ap, cfg)
	first := waitMasterRFPacket(t, entered)
	if !m.applyMobility(context.Background(), ap, cfg) {
		t.Fatal("initial callback submission failed")
	}
	m.resyncConfiguration(ap)
	// Observe the very same consumed callbacks in the new worker generation.
	m.applyReporting(context.Background(), ap, cfg)
	m.queueRoamingWorkingChannels(context.Background(), ap)
	silence := effectiveRoamSilence(cfg.Mobility)
	m.submitRuntimeControl(context.Background(), ap, "roaming-mode", struct {
		Mode    int
		Silence RoamSilence
	}{actualMobilityMode(cfg), silence}, []capwap.Element{privateSetting(0x9d, capwap.PrivSilenceParams{A: silence.Count, B: silence.Seconds}.AssembleValue())})
	parameters := roamingParametersFor(ap.ID, cfg)
	m.submitRuntimeControl(context.Background(), ap, "roaming", parameters, []capwap.Element{privateSetting(0x57, parameters.wire())})
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
	if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x55, 0x66, 0x9d, 0x57}) {
		t.Fatal("resync tail duplicated accepted native callbacks", got)
	}
	m.masterTimeSyncNeeded(ap) // A distinct native master must replay them.
	m.applyBalance(context.Background(), ap, cfg)
	m.applyReporting(context.Background(), ap, cfg)
	m.applyMobility(context.Background(), ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x55, 0x66, 0x9d, 0x57, 0x55, 0x66, 0x9d, 0x57}) {
		t.Fatal("new logical master lost unconditional callbacks", got)
	}
}

func TestRuntimeOldReceiptCannotOverwriteIdenticalNewMasterControl(t *testing.T) {
	m, f, ap, cfg := runtimeControlFixture(t)
	entered, _ := holdInterleaveACK(t, f)
	m.applyReporting(context.Background(), ap, cfg)
	first := waitMasterRFPacket(t, entered)
	m.masterTimeSyncNeeded(ap)
	m.applyReporting(context.Background(), ap, cfg)
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	state := m.status[ap.ID+"/reporting"]
	m.mu.Unlock()
	if state.State != "acknowledged" {
		t.Fatal("old negative receipt overwrote a new identical request", state)
	}
	if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x55, 0x55}) {
		t.Fatal("new master did not submit exactly one fresh control", got)
	}
}

func TestRuntimeRoamEditDoesNotReinvokeMasterReportingOrWorkingChannelCallbacks(t *testing.T) {
	m, f, ap, _ := runtimeControlFixture(t)
	m.mu.Lock()
	err := m.saveManagement(m.config) // Normalize the raw fixture before the two real events.
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.snapshot()
	m.applyReporting(context.Background(), ap, cfg)
	m.applyMobility(context.Background(), ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	next := m.config
	p := *next.Mobility
	p.Default.Difference++
	next.Mobility = &p
	err = m.saveManagement(next)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	cfg = m.snapshot()
	m.applyReporting(context.Background(), ap, cfg)
	m.applyMobility(context.Background(), ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x55, 0x66, 0x9d, 0x57, 0x57}) {
		t.Fatal("live ac_roam edit fabricated master-only callbacks", got)
	}
}

func TestRuntimeWorkingChannelQueueFailureStillAttemptsRoamTail(t *testing.T) {
	m, f, ap, cfg := runtimeControlFixture(t)
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour) // AP DB has advanced beyond the available CAP transport.
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	if m.applyMobility(context.Background(), ap, cfg) {
		t.Fatal("failed66 submission reported success")
	}
	m.mu.Lock()
	first := m.runtimeControls[ap.ID+"/master-working-channels"]
	modeFlight := m.runtimeControls[ap.ID+"/roaming-mode"]
	roamFlight := m.runtimeControls[ap.ID+"/roaming"]
	if first == nil || first.Submitted || modeFlight == nil || roamFlight == nil || modeFlight.Submitted || roamFlight.Submitted {
		m.mu.Unlock()
		t.Fatal("failed66 consumed the 9d/57 attempts or falsely marked them submitted", first, modeFlight, roamFlight)
	}
	m.mu.Unlock()
	if m.applyMobility(context.Background(), ap, cfg) {
		t.Fatal("poll revived a consumed native callback failure")
	}
	m.mu.Lock()
	repeated := m.runtimeControls[ap.ID+"/master-working-channels"] != first || m.runtimeControls[ap.ID+"/roaming-mode"] != modeFlight || m.runtimeControls[ap.ID+"/roaming"] != roamFlight
	m.mu.Unlock()
	if repeated || len(runtimeControlOrder(f)) != 0 {
		t.Fatal("failed callback introduced a repeat attempt or packet")
	}
}

func TestRuntimeACSDeadlineStartsAfterModeSubmissionWithoutWaitingForAPACK(t *testing.T) {
	m, f, ap, cfg := runtimeControlFixture(t)
	cfg.Mobility.NetworkMode, cfg.Mobility.CurrentMode = 1, 1
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	m.applyReporting(context.Background(), ap, cfg)
	first := waitMasterRFPacket(t, entered)
	if !m.applyMobility(context.Background(), ap, cfg) {
		t.Fatal("mode submission waited for the prior AP ACK")
	}
	now := time.Now()
	m.mu.Lock()
	err := m.startHighPerformanceACSLocked(now)
	state, deadline := m.highPerformance.State, m.highPerformance.Deadline
	m.mu.Unlock()
	t.Cleanup(func() { m.mu.Lock(); defer m.mu.Unlock(); m.highPerformance.resetCollection() })
	if err != nil || state != "collecting" || deadline != now.Add(6*time.Second) {
		t.Fatal("native collection timer waited for mode ACK", err, state, deadline)
	}
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
}

func TestRuntimeStatisticsAndRoamingUseOriginalRoleFilter(t *testing.T) {
	for _, role := range []string{"sensor", "encapsulated-router"} {
		t.Run(role, func(t *testing.T) {
			m, f, ap, cfg := runtimeControlFixture(t)
			if role == "sensor" {
				ap.ProductType = 2
			} else {
				ap.Encapsulated, ap.ProductType = true, 1
			}
			m.mu.Lock()
			m.known[ap.ID] = ap
			m.mu.Unlock()
			m.applyReporting(context.Background(), ap, cfg)
			m.applyMobility(context.Background(), ap, cfg)
			checksumReceiptBarrier(t, m, ap)
			if got := runtimeControlOrder(f); len(got) != 0 {
				t.Fatal("capability alone bypassed native role filter", role, got)
			}
		})
	}
}

func TestRuntimeFailedGlobalModeAttemptDoesNotRetainRetryPriority(t *testing.T) {
	m, _, ap, _ := runtimeControlFixture(t)
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
	ap.GeneralCapabilities = []uint32{0, 0, 1 << 8}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.broadcastModeChangeLocked()
	broadcast := m.modeBroadcast
	state := m.status[ap.ID+"/roaming-mode"]
	m.mu.Unlock()
	if broadcast.Result != 0 || broadcast.Failures != 1 || len(broadcast.Calls) != 2 || broadcast.Calls[1].Kind != "roaming" {
		t.Fatal("native global operation stopped after a callback returned1", broadcast)
	}
	if state.State != "blocked" {
		t.Fatal("submission failure lost its diagnostic", state)
	}
}

func TestRuntimeFailureDoesNotBlockNativeConfigurationChecksum(t *testing.T) {
	for _, kind := range []string{"roaming", "roaming-mode", "ap-settings", "balance", "band-navigation"} {
		t.Run(kind, func(t *testing.T) {
			m, f, ap, cfg := checksumReceiptFixture(t)
			ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
			if !m.dirtyWLANConfiguration(ap, generation) {
				t.Fatal("missing native checksum flag")
			}
			m.mu.Lock()
			if m.runtimeControls == nil {
				m.runtimeControls = map[string]*runtimeControlSubmission{}
			}
			m.runtimeControls[ap.ID+"/"+kind] = &runtimeControlSubmission{AP: ap, Submitted: true}
			m.status[ap.ID+"/"+kind] = ApplyStatus{AP: ap.ID, Service: kind, State: "failed", Error: "late transport result"}
			m.mu.Unlock()
			m.commitAP(ctx, ap, cfg)
			expireChecksumTimers(t, m)
			if got := checksumWireValues(f); len(got) != 1 {
				t.Fatal("unrelated runtime diagnostic suppressed native checksum delivery", kind, got)
			}
			m.mu.Lock()
			state, diagnostic := m.status[ap.ID+"/configuration-commit"], m.status[ap.ID+"/"+kind]
			m.mu.Unlock()
			if state.State != "acknowledged" || diagnostic.State != "failed" {
				t.Fatal("independent completion hid a diagnostic or lost its own receipt", state, diagnostic)
			}
		})
	}
}

func TestControlWireTraceCoversAllFourRoamingControls(t *testing.T) {
	p := defaultMobility()
	params := roamingParametersFor("ap", Config{Mobility: &p})
	silence := capwap.PrivSilenceParams{A: 3, B: 30}
	elements := []capwap.Element{
		privateSetting(0x55, capwap.PrivStatisticsControl{A: 1, B: 1, C: 1, D: 120, E: 30, F: 120}.AssembleValue()),
		privateSetting(0x66, (capwap.PrivApWorkingChannelList{}).AssembleValue()),
		privateSetting(0x9d, silence.AssembleValue()),
		privateSetting(0x57, params.wire()),
	}
	trace := controlWireTrace(elements)
	want := []struct {
		typ, n int
	}{{0x55, 9}, {0x66, 24}, {0x9d, 3}, {0x57, 36}}
	if len(trace) != len(want) {
		t.Fatal("control trace dropped a roaming element", trace)
	}
	for i, w := range want {
		if trace[i]["type"] != uint16(w.typ) || trace[i]["length"] != w.n || trace[i]["hex"] == "" {
			t.Fatal("control trace payload metadata differs", i, trace[i], w)
		}
		if len(trace[i]["hex"].(string)) != w.n*2 {
			t.Fatal("control trace hex truncated", i, trace[i])
		}
	}
}

func TestStatisticsControlExplicitRefreshRebuildsCacheAndDedupKey(t *testing.T) {
	m, _ := testController(t)
	p := defaultMobility()
	p.Default.Statistics, p.Default.StatisticsInterval = true, 17
	m.mu.Lock()
	m.config.Mobility = &p
	m.applied["ap/reporting"] = "stale"
	m.mu.Unlock()
	got := m.RefreshStatisticsControl()
	if got.B != 1 || got.E != 17 {
		t.Fatal("explicit refresh did not rebuild 0x55 from current config", got)
	}
	m.mu.Lock()
	_, stale := m.applied["ap/reporting"]
	cached := *m.statisticsDB
	m.mu.Unlock()
	if stale || cached != got {
		t.Fatal("explicit refresh kept stale reporting dedup or cache", stale, cached)
	}
}
