package admin

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// Advance the controller clock explicitly in tests which inspect a completed
// configuration batch. This executes the real expiry/ACK/settlement paths;
// it does not turn delayed production commits into immediate ones.
func expireChecksumTimers(t *testing.T, m *Manager) {
	t.Helper()
	m.mu.Lock()
	var due time.Time
	for _, timer := range m.checksumTimers {
		if timer.Pending != nil && timer.Due.After(due) {
			due = timer.Due
		}
	}
	m.mu.Unlock()
	if due.IsZero() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, delivery := range m.fireChecksumTimers(ctx, due) {
		m.finishChecksumDelivery(ctx, delivery)
	}
}

func checksumWireValues(f *deferredAP) [][16]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var values [][16]byte
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x25 && len(el.Value) == 26 && binary.BigEndian.Uint16(el.Value[6:8]) == 0x41 {
				values = append(values, [16]byte(el.Value[10:]))
			}
		}
	}
	return values
}

func TestChecksumTimerDeadlinesMatchOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/checksum-timer-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Previous, Now uint32
			Fault         string
			Expiry        bool
			FirstUpdate   uint32 `json:"first_update"`
			Trace         [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil {
		t.Fatal(err)
	}
	matched := 0
	for _, row := range evidence.Rows {
		if row.Fault != "none" || row.Expiry {
			continue
		}
		matched++
		now := time.Unix(int64(row.Now), 0)
		first, due, immediate := checksumTimerDeadline(row.Previous, row.Now, now)
		if first != row.FirstUpdate {
			t.Fatal("native first-update time differs", row, first)
		}
		for _, event := range row.Trace {
			var kind string
			_ = json.Unmarshal(event[0], &kind)
			if kind == "send" && (!immediate || !due.Equal(now)) {
				t.Fatal("native maximum boundary differs", row, due, immediate)
			}
			if kind == "add_os_timer" {
				var seconds int
				_ = json.Unmarshal(event[1], &seconds)
				if immediate || due.Sub(now) != time.Duration(seconds)*time.Second {
					t.Fatal("native rearm gap differs", row, due, immediate)
				}
			}
		}
	}
	if matched != 6 {
		t.Fatal("missing normal and unsigned-wrap vectors", matched)
	}
}

func armTestChecksum(t *testing.T, m *Manager, ap cweng.APStatus, cfg Config, now time.Time) *checksumDelivery {
	t.Helper()
	ctx, generation, current := m.masterPolicyContext(context.Background(), ap)
	if !current || !m.dirtyConfiguration(ap, generation) {
		t.Fatal("invalid timer test epoch")
	}
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	raw := cfg
	cfg.Services = wlanPolicyServices(cfg.Services)
	version := configurationKey(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, valid := m.submitChecksumCommit(ctx, ap, cfg, raw, generation, revision, version, true, now)
	if !valid {
		t.Fatal("timer submission rejected")
	}
	return delivery
}

func TestChecksumTimerRearmsUntilStrictMaximumThenStartsNewWindow(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	cfg := Config{}
	for _, second := range []int64{100, 105, 160, 161, 162} {
		delivery := armTestChecksum(t, m, ap, cfg, time.Unix(second, 0))
		m.mu.Lock()
		timer := *m.checksumTimers[ap.ID]
		m.mu.Unlock()
		if second == 161 {
			if delivery == nil || delivery.ticket == nil || timer.First != 0 || timer.Pending != nil {
				t.Fatal("strict maximum did not dispatch and clear", timer)
			}
			m.finishChecksumDelivery(context.Background(), delivery)
		} else {
			wantFirst, delay := uint32(100), int64(13)
			if second == 100 || second == 162 {
				wantFirst, delay = uint32(second), 10
			}
			if delivery != nil || timer.First != wantFirst || timer.Due.Unix() != second+delay {
				t.Fatal("first-update window or deadline differs", second, timer)
			}
		}
	}
	if got := checksumWireValues(f); len(got) != 1 {
		t.Fatal("pending timers sent before expiry", got)
	}
}

func TestChecksumTimerPreservesSnapshotAcrossMasterAndDoesNotRollBackDesiredDB(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	if delivery := armTestChecksum(t, m, ap, Config{Version: 1}, time.Unix(100, 0)); delivery != nil {
		t.Fatal("initial timer sent immediately")
	}
	m.mu.Lock()
	old := m.checksumTimers[ap.ID].Pending.Sum
	m.mu.Unlock()
	newer := [16]byte{9, 8, 7}
	if err := m.engine.SetDesiredConfigChecksum(ap.ID, newer); err != nil {
		t.Fatal(err)
	}
	m.masterTimeSyncNeeded(ap)
	for _, delivery := range m.fireChecksumTimers(context.Background(), time.Unix(110, 0)) {
		m.finishChecksumDelivery(context.Background(), delivery)
	}
	got := checksumWireValues(f)
	if len(got) != 1 || got[0] != old {
		t.Fatal("expiry did not send its saved snapshot to the current master", got, old)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "config-checksums.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string][16]byte
	if err := json.Unmarshal(b, &saved); err != nil || saved[ap.ID] != newer {
		t.Fatal("old timer rolled back the desired DB sum", saved, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settled[ap.ID] != "" {
		t.Fatal("old master epoch ACK settled a new batch")
	}
}

func TestChecksumTimerOldACKDoesNotConsumeRearm(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	armTestChecksum(t, m, ap, Config{Version: 1}, time.Unix(100, 0))
	entered, release := holdInterleaveACK(t, f)
	deliveries := m.fireChecksumTimers(context.Background(), time.Unix(110, 0))
	if len(deliveries) != 1 {
		t.Fatal("timer did not fire")
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("timer marker not received")
	}
	armTestChecksum(t, m, ap, Config{Version: 2}, time.Unix(120, 0))
	release(packet)
	m.finishChecksumDelivery(context.Background(), deliveries[0])
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	if timer.Pending == nil || timer.First != 120 || timer.Pending.Config.Version != 2 || m.settled[ap.ID] != "" {
		m.mu.Unlock()
		t.Fatal("old ACK consumed the new timer/batch")
	}
	m.mu.Unlock()
	expireChecksumTimers(t, m)
	if got := checksumWireValues(f); len(got) != 2 || got[0] == got[1] {
		t.Fatal("new snapshot was not delivered", got)
	}
}

func TestChecksumTimerRunLoopDeliversAndStopsWithoutWaitingTenSeconds(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	armTestChecksum(t, m, ap, Config{}, time.Now().Add(-11*time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.runChecksumTimers(ctx) }()
	defer func() { cancel(); <-done }()
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-timeout.C:
			t.Fatal("real scheduler did not dispatch the elapsed timer")
		case <-poll.C:
			m.mu.Lock()
			settled := m.settled[ap.ID] != ""
			m.mu.Unlock()
			if settled {
				if got := checksumWireValues(f); len(got) != 1 {
					t.Fatal("unexpected timer dispatch count", got)
				}
				return
			}
		}
	}
}

func TestChecksumTimerNativeAggregateCopiedToWire(t *testing.T) {
	evidence := readNativeChecksumAdapterOracle(t)
	m, f, ap := multicastDispatchFixture(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3})
	m.known[ap.ID] = ap
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	want, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Unlike the synthetic legacy fixture, native provenance must survive
	// the preparation path as well as the final packet encoder.
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.dirtyConfiguration(ap, generation)
	m.commitAP(ctx, ap, cfg)
	if len(checksumWireValues(f)) != 0 {
		t.Fatal("native marker bypassed its timer")
	}
	expireChecksumTimers(t, m)
	got := checksumWireValues(f)
	if len(got) != 1 || got[0] != want {
		t.Fatal("native timer payload differs", got, hex.EncodeToString(want[:]))
	}
}

func TestChecksumTimerReconnectResolvesNewTransportWithoutSettlingOldBatch(t *testing.T) {
	m, oldAP, ap := multicastDispatchFixture(t)
	armTestChecksum(t, m, ap, Config{Version: 1}, time.Unix(100, 0))
	mac, err := net.ParseMAC(ap.ID)
	if err != nil {
		t.Fatal(err)
	}
	newAP, replacement := newDeferredAP(t, m.engine, func(p *capwap.ParsedPacket) {
		for i := range p.Elements {
			if p.Elements[i].Type == 0x26 {
				copy(p.Elements[i].Value[8:14], mac)
			}
		}
	})
	if replacement.ID != ap.ID || replacement.ConnectedAt.Equal(ap.ConnectedAt) {
		t.Fatal("fixture did not replace the real CAP session")
	}
	for _, delivery := range m.fireChecksumTimers(context.Background(), time.Unix(110, 0)) {
		m.finishChecksumDelivery(context.Background(), delivery)
		if delivery.commit.Receipt == nil || !delivery.commit.Receipt.Connection.Equal(replacement.ConnectedAt) || !delivery.commit.Acknowledged {
			t.Fatal("receipt did not follow actual expiry recipient")
		}
	}
	if len(checksumWireValues(oldAP)) != 0 || len(checksumWireValues(newAP)) != 1 {
		t.Fatal("AP DB timer did not resolve the replacement master transport")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settled[ap.ID] != "" {
		t.Fatal("replacement session inherited the old commit's ACK")
	}
}

func TestChecksumTimerEntryDeletionCancelsButStandbyExpiryOnlyDropsDelivery(t *testing.T) {
	for _, remove := range []bool{false, true} {
		m, f, ap := multicastDispatchFixture(t)
		armTestChecksum(t, m, ap, Config{}, time.Unix(100, 0))
		m.inventoryMu.Lock()
		m.mu.Lock()
		if remove {
			if err := m.forgetMeshAPLocked(ap); err != nil {
				m.mu.Unlock()
				m.inventoryMu.Unlock()
				t.Fatal(err)
			}
		} else {
			standby := ap
			standby.MultiLink = 0
			m.known[ap.ID] = standby
		}
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		deliveries := m.fireChecksumTimers(context.Background(), time.Unix(110, 0))
		if remove && len(deliveries) != 0 || !remove && len(deliveries) != 1 {
			t.Fatal("entry deletion and no-recipient expiry were conflated", remove, len(deliveries))
		}
		for _, delivery := range deliveries {
			m.finishChecksumDelivery(context.Background(), delivery)
		}
		if len(checksumWireValues(f)) != 0 {
			t.Fatal("timer delivered to a deleted/standby AP")
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "config-checksums.json"))
		if err != nil {
			t.Fatal(err)
		}
		var saved map[string][16]byte
		if err := json.Unmarshal(b, &saved); err != nil {
			t.Fatal(err)
		}
		_, retained := saved[ap.ID]
		if retained == remove {
			t.Fatal("desired checksum DB did not follow the AP entry lifetime", remove, saved)
		}
		m.mu.Lock()
		if timer := m.checksumTimers[ap.ID]; timer != nil && (timer.Pending != nil || timer.First != 0) {
			m.mu.Unlock()
			t.Fatal("no-recipient expiry did not clear the timer window")
		}
		m.mu.Unlock()
	}
}

func TestChecksumTimerRRMExcludesWLANDrainButNotMulticastChange(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	m.mu.Lock()
	m.rrmJobs["running"] = RRMJob{State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}}
	m.wlanPacketStateLocked(ap).RRM = true
	m.mu.Unlock()
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.dirtyConfiguration(ap, generation) // The RF/RRM producer still commits directly.
	m.commitAP(ctx, ap, Config{})
	if len(checksumWireValues(f)) != 1 {
		t.Fatal("RRM RF direct commit was suppressed")
	}
	m.dirtyWLANConfiguration(ap, generation)
	m.commitAP(ctx, ap, Config{})
	if len(checksumWireValues(f)) != 1 {
		t.Fatal("RRM WLAN drain incorrectly sent another marker")
	}
	m.mu.Lock()
	delete(m.rrmJobs, "running")
	m.wlanPacketStateLocked(ap).RRM = false
	m.mu.Unlock()
	m.commitAP(ctx, ap, Config{})
	if len(checksumWireValues(f)) != 1 {
		t.Fatal("consumed WLAN flag revived after RRM finished")
	}
	m.mu.Lock()
	m.rrmJobs["running"] = RRMJob{State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}}
	m.wlanPacketStateLocked(ap).RRM = true
	m.mu.Unlock()
	cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1", Enabled: true}})
	m.applyMulticastGroups(context.Background(), ap, cfg)
	m.mu.Lock()
	armed := m.checksumTimers[ap.ID].Pending != nil
	m.mu.Unlock()
	if !armed {
		t.Fatal("independent multicast producer inherited the WLAN RRM gate")
	}
}

func TestChecksumTimerFailureConsumesExpiryAndDoesNotRetryAtBatchTail(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	armTestChecksum(t, m, ap, Config{}, time.Unix(100, 0))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, delivery := range m.fireChecksumTimers(ctx, time.Unix(110, 0)) {
		m.finishChecksumDelivery(context.Background(), delivery)
	}
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	if timer.First != 0 || timer.Pending != nil || timer.Last == nil {
		m.mu.Unlock()
		t.Fatal("failed sender did not consume its timer")
	}
	status := m.status[ap.ID+"/configuration-commit"]
	status.At = status.At.Add(-31 * time.Second)
	m.status[ap.ID+"/configuration-commit"] = status
	m.mu.Unlock()
	m.commitAP(context.Background(), ap, Config{})
	if len(checksumWireValues(f)) != 0 {
		t.Fatal("ordinary reconcile retried an already consumed native timer")
	}
}

func TestChecksumCheckpointOldEpochCannotUpdateDesiredDB(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
	desired := [16]byte{7}
	if err := m.engine.SetDesiredConfigChecksum(ap.ID, desired); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.invalidateMasterPolicyLocked(ap.ID)
	m.mu.Unlock()
	if err := m.checkpoint(ctx, ap.ID, [16]byte{1}, ap); err == nil {
		t.Fatal("old checkpoint was accepted")
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "config-checksums.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string][16]byte
	if err := json.Unmarshal(b, &saved); err != nil || saved[ap.ID] != desired || len(checksumWireValues(f)) != 0 {
		t.Fatal("old checkpoint modified current desired state", saved, err)
	}
}

func TestChecksumTimerWallClockJumpDoesNotChangeMonotonicMaximum(t *testing.T) {
	for _, wall := range []int64{100, 1700000000, 1} {
		now := time.Unix(wall, 0)
		first, due, immediate := checksumTimerDeadline(100, 105, now)
		if first != 100 || immediate || due.Sub(now) != 13*time.Second {
			t.Fatal("wall-clock change altered the native monotonic window", wall, first, due, immediate)
		}
	}
}
