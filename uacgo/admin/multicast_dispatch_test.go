package admin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestMulticastMasterWhitelistPrecedesWLANContinuationsAndReplaysWithoutADD(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ap.GeneralCapabilities = []uint32{1 << 4, 1 << 11}
	cfg.MulticastGroups = []MulticastGroup{{IP: "239.1.1.1", Enabled: true, Relay: true}}
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0x74, 1
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	if err := m.apply(ctx, ap, cfg.Services[0], cfg); err != nil {
		t.Fatal("independent whitelist rejection aborted WLAN", err)
	}
	m.applyMulticastGroups(ctx, ap, cfg)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	want := []uint16{0x400, 0x70, 0x72, 0x71, 0x73, 0x74, 0x400, 0x400, 0x71, 0x73}
	if got := multicastPacketTypes(f); !reflect.DeepEqual(got, want) {
		t.Fatal("native enter-RUN/continuation order differs", got, want)
	}
	m.masterTimeSyncNeeded(ap)
	m.initializeConfigurationMaster(ap, false)
	m.prepareWLANBatch(context.Background(), ap, cfg)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	want = append(want, 0x70, 0x72, 0x71, 0x73, 0x74)
	if got := multicastPacketTypes(f); !reflect.DeepEqual(got, want) {
		t.Fatal("matching master omitted whitelist or fabricated WLAN ADD", got, want)
	}
	m.mu.Lock()
	st := m.status[ap.ID+"/multicast-groups"]
	timer := m.checksumTimers[ap.ID]
	m.mu.Unlock()
	if st.State != "acknowledged" || timer != nil && timer.Pending != nil {
		t.Fatal("master-only whitelist incorrectly armed a timer or lost its real ACK", st)
	}
}

func TestMulticastObserverTimeoutDoesNotFinishAcceptedDelivery(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1", Enabled: true}})
	entered, release := holdInterleaveACK(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	m.applyMulticastGroups(ctx, ap, cfg)
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-time.After(time.Second):
		t.Fatal("accepted whitelist was not sent")
	}
	m.mu.Lock()
	st := m.status[ap.ID+"/multicast-groups"]
	_, pending := m.multicastChanges[ap.ID]
	flight := m.multicastGroupFlights[ap.ID]
	m.mu.Unlock()
	if st.State != "queued" || pending || flight == nil {
		t.Fatal("observer deadline replaced transport completion", st, pending, flight)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(held)
	fence, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err := m.engine.Request(fence, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	st = m.status[ap.ID+"/multicast-groups"]
	flight = m.multicastGroupFlights[ap.ID]
	m.mu.Unlock()
	if st.State != "acknowledged" || flight != nil {
		t.Fatal("late real ACK was not retained", st, flight)
	}
}

func multicastDispatchFixture(t *testing.T) (*Manager, *deferredAP, cweng.APStatus) {
	t.Helper()
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{1 << 4, 1 << 11}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	return m, f, ap
}

func saveMulticastList(t *testing.T, m *Manager, rows []MulticastGroup) Config {
	t.Helper()
	if rows == nil {
		rows = []MulticastGroup{}
	}
	if w := callManagement(t, m, "POST", "multicast-groups", rows); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	return m.snapshot()
}

// Seed pre-existing DB rows without inventing a live callback. Each actual
// save below the fixture now has its own native collector event.
func seedMulticastList(t *testing.T, m *Manager, rows []MulticastGroup) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg := m.config
	if err := planNativeIPUpdate(&cfg, rows); err != nil {
		t.Fatal(err)
	}
	m.config = cfg
}

func multicastDispatchCounts(f *deferredAP) []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var result []uint32
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x25 && len(el.Value) >= 14 && binary.BigEndian.Uint16(el.Value[6:8]) == 0x74 {
				result = append(result, binary.BigEndian.Uint32(el.Value[10:14]))
			}
		}
	}
	return result
}

func TestMulticastDispatchMatchesNativeInitialAndChangeVectors(t *testing.T) {
	b, err := os.ReadFile("../../docs/multicast-dispatch-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Mode  string
			Count int
			Fault string
			Trace [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil {
		t.Fatal(err)
	}
	if len(evidence.Rows) != 228 {
		t.Fatal("native branch evidence missing", len(evidence.Rows))
	}
	matched := 0
	for _, row := range evidence.Rows {
		if row.Fault != "none" || row.Mode == "change" {
			continue
		}
		matched++
		t.Run(fmt.Sprintf("%s/%d", row.Mode, row.Count), func(t *testing.T) {
			m, f, ap := multicastDispatchFixture(t)
			var rows []MulticastGroup
			for i := 0; i < row.Count; i++ {
				rows = append(rows, MulticastGroup{IP: fmt.Sprintf("239.1.2.%d", i+1), Enabled: true, Relay: true})
			}
			cfg := Config{MulticastGroups: rows}
			if row.Mode == "callback" {
				// Deleting an occupied disabled row is a real DB change even
				// when both the old and the new collectors contain no IPs.
				seedMulticastList(t, m, []MulticastGroup{{IP: "239.9.9.9"}})
				cfg = saveMulticastList(t, m, rows)
			}
			m.applyMulticastGroups(context.Background(), ap, cfg)
			var want []uint32
			for _, event := range row.Trace {
				var kind string
				if err := json.Unmarshal(event[0], &kind); err != nil {
					t.Fatal(err)
				}
				if kind == "private74" {
					var count uint32
					if err := json.Unmarshal(event[1], &count); err != nil {
						t.Fatal(err)
					}
					want = append(want, count)
				}
			}
			if got := multicastDispatchCounts(f); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatal("native send count differs", got, want)
			}
		})
	}
	if matched != 9 {
		t.Fatal("normal native vectors not covered", matched)
	}
}

func TestMulticastInitialEmptyDisabledAndHistoricalOwnerDoNotSend(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			m, f, ap := multicastDispatchFixture(t)
			if err := m.touchPolicy(ap.ID, "multicast-groups"); err != nil {
				t.Fatal(err)
			}
			cfg := Config{}
			if disabled {
				cfg.MulticastGroups = []MulticastGroup{{IP: "239.1.1.1", Relay: true}}
			}
			for i := 0; i < 3; i++ {
				m.applyMulticastGroups(context.Background(), ap, cfg)
				m.masterTimeSyncNeeded(ap)
				m.resyncConfiguration(ap)
			}
			if got := multicastDispatchCounts(f); len(got) != 0 {
				t.Fatal("empty enter-RUN replay sent historical clear", got)
			}
		})
	}
}

func TestMulticastLiveDisabledEditsClearOnceAndCommitAfterPolicy(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	ctx := context.Background()
	for _, rows := range [][]MulticastGroup{
		{{IP: "239.1.1.1"}},
		{{IP: "239.1.1.2"}},
		nil,
	} {
		cfg := saveMulticastList(t, m, rows)
		m.applyMulticastGroups(ctx, ap, cfg)
		m.commitAP(ctx, ap, cfg)
		expireChecksumTimers(t, m)
		m.applyMulticastGroups(ctx, ap, cfg)
	}
	// Saving the same empty list is not a native add/del/set event.
	cfg := saveMulticastList(t, m, nil)
	m.applyMulticastGroups(ctx, ap, cfg)
	got := multicastDispatchCounts(f)
	if fmt.Sprint(got) != "[0 0 0]" {
		t.Fatal("disabled edit/removal lost or repeated clear", got)
	}
	events := sendTimingEvents(f)
	if fmt.Sprint(events) != fmt.Sprint([]uint16{0x74, 0x41, 0x74, 0x41, 0x74, 0x41}) {
		t.Fatal("policy was not submitted before its commit", events)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.multicastChanges) != 0 {
		t.Fatal("successful changes retained as pending", m.multicastChanges)
	}
}

func TestMulticastAcceptedNegativeACKDoesNotRetryOrCancelTimer(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	ctx := context.Background()
	// Begin with a disabled DB row; no historical policy owner is needed.
	seedMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1"}})
	cfg := saveMulticastList(t, m, nil)
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0x74, 1
	f.mu.Unlock()
	m.applyMulticastGroups(ctx, ap, cfg)
	m.commitAP(ctx, ap, cfg)
	if got := sendTimingEvents(f); fmt.Sprint(got) != "[116]" {
		t.Fatal("failed clear incorrectly committed", got)
	}
	m.mu.Lock()
	if _, ok := m.multicastChanges[ap.ID]; ok || m.status[ap.ID+"/multicast-groups"].State != "failed" {
		m.mu.Unlock()
		t.Fatal("ACK result rolled back an accepted native foreach callback")
	}
	next := m.config
	off := false
	next.APDefaults.LED = &off
	if err := m.saveManagement(next); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	st := m.status[ap.ID+"/multicast-groups"]
	st.At = st.At.Add(-31 * time.Second)
	m.status[ap.ID+"/multicast-groups"] = st
	m.mu.Unlock()
	cfg = m.snapshot()
	m.applyMulticastGroups(ctx, ap, cfg)
	m.commitAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	if got := sendTimingEvents(f); fmt.Sprint(got) != "[116 65]" {
		t.Fatal("negative ACK retried the business callback or cancelled its timer", got)
	}
}

func TestMulticastLateACKCannotConsumeNewChangeOrMasterEpoch(t *testing.T) {
	for _, clearAgain := range []bool{false, true} {
		t.Run(fmt.Sprint(clearAgain), func(t *testing.T) {
			m, f, ap := multicastDispatchFixture(t)
			seedMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1"}})
			cfg := saveMulticastList(t, m, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			entered, release := holdInterleaveACK(t, f)
			done := make(chan struct{})
			go func() { defer close(done); m.applyMulticastGroups(ctx, ap, cfg) }()
			defer func() { cancel(); <-done }()
			var packet *capwap.ParsedPacket
			select {
			case packet = <-entered:
			case <-ctx.Done():
				t.Fatal("clear not sent")
			}
			newCfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.2.2.2", Enabled: true}})
			if clearAgain {
				newCfg = saveMulticastList(t, m, nil)
			}
			m.resyncConfiguration(ap)
			release(packet)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("old clear did not finish")
			}
			m.mu.Lock()
			change, pending := m.multicastChanges[ap.ID]
			stale := m.applied[ap.ID+"/multicast-groups"]
			m.mu.Unlock()
			if !pending || change.Version != multicastConfigurationVersion(newCfg.MulticastGroups) || stale != "" {
				t.Fatal("old ACK consumed new event or republished old signature", pending, change, stale)
			}
			m.applyMulticastGroups(ctx, ap, newCfg)
			want := "[0 1]"
			if clearAgain {
				want = "[0 1 0]"
			}
			if got := multicastDispatchCounts(f); fmt.Sprint(got) != want {
				t.Fatal("new master lost latest list", got)
			}
		})
	}
}

func TestMulticastSessionLossAndFailedSaveDoNotCreateHistoricalClear(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1"}})
	m.mu.Lock()
	path := m.path
	m.path = t.TempDir() // atomic rename cannot replace an existing directory.
	m.mu.Unlock()
	if w := callManagement(t, m, "POST", "multicast-groups", []MulticastGroup{}); w.Code != 400 {
		t.Fatal("failed save accepted", w.Code)
	}
	m.mu.Lock()
	m.path = path
	if m.multicastChanges[ap.ID].Version != multicastConfigurationVersion(cfg.MulticastGroups) {
		m.mu.Unlock()
		t.Fatal("failed save published a deletion event")
	}
	m.clearAPSessionLocked(ap.ID, ap.ConnectedAt)
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Second)
	m.known[ap.ID] = ap
	m.mu.Unlock()
	m.applyMulticastGroups(context.Background(), ap, cfg)
	if got := multicastDispatchCounts(f); len(got) != 0 {
		t.Fatal("new session inherited an old zero-count event", got)
	}
}

func TestMulticastDirtyBoundaryFollowsSubmissionAndOnlyLiveCallback(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			m, f, ap := multicastDispatchFixture(t)
			rows := []MulticastGroup{{IP: "239.1.1.1", Enabled: true}}
			cfg := Config{MulticastGroups: rows}
			if live {
				cfg = saveMulticastList(t, m, rows)
			}
			cancelled, cancel := context.WithCancel(context.Background())
			cancel()
			m.applyMulticastGroups(cancelled, ap, cfg)
			m.mu.Lock()
			if m.batchRevision[ap.ID] != 0 {
				m.mu.Unlock()
				t.Fatal("failed submission dirtied a checksum batch")
			}
			st := m.status[ap.ID+"/multicast-groups"]
			st.At = st.At.Add(-31 * time.Second)
			m.status[ap.ID+"/multicast-groups"] = st
			m.mu.Unlock()
			entered, release := holdInterleaveACK(t, f)
			ctx, doneCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer doneCancel()
			done := make(chan struct{})
			go func() { defer close(done); m.applyMulticastGroups(ctx, ap, cfg) }()
			defer func() { doneCancel(); <-done }()
			var packet *capwap.ParsedPacket
			select {
			case packet = <-entered:
			case <-ctx.Done():
				t.Fatal("policy not queued")
			}
			if live {
				// Receipt can race the controller's checksum calculation.
				// Wait for its arm notification while the AP ACK stays held.
				select {
				case <-m.checksumWake:
				case <-ctx.Done():
					t.Fatal("live callback did not arm before its ACK")
				}
			}
			m.mu.Lock()
			revision := m.batchRevision[ap.ID]
			timer := m.checksumTimers[ap.ID]
			armed := timer != nil && timer.Pending != nil
			m.mu.Unlock()
			want := uint64(0)
			if live {
				want = 1
			}
			if revision != want {
				t.Fatal("initial/live submission boundary differs before ACK", revision, want)
			}
			if armed != live {
				t.Fatal("native timer arm incorrectly waited for ACK or ran on enter-RUN", armed, live)
			}
			release(packet)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("ACK did not finish")
			}
		})
	}
}

func TestMulticastRecipientsMatchNativeRoleMaskAndMasterGate(t *testing.T) {
	for role := uint8(0); role <= 9; role++ {
		for _, active := range []bool{false, true} {
			t.Run(fmt.Sprintf("role%d/master%t", role, active), func(t *testing.T) {
				m, f, ap := multicastDispatchFixture(t)
				ap = frequencyRoleAP(role, ap, "02:00:00:00:00:01")
				if role == 9 {
					ap.ProductType = 4
				}
				ap.MultiLink = 0
				if active {
					ap.MultiLink = 1
				}
				m.mu.Lock()
				m.known[ap.ID] = ap
				m.mu.Unlock()
				cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1"}})
				m.applyMulticastGroups(context.Background(), ap, cfg)
				want := 0
				if active && (role <= 4 || role == 6 || role == 8) {
					want = 1
				}
				if got := multicastDispatchCounts(f); len(got) != want {
					t.Fatal("recipient mask differs", got, want)
				}
			})
		}
	}
}
