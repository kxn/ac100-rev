package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func nativeDeletionChecksumFixture(t *testing.T) (*Manager, *deferredAP, cweng.APStatus, Config, [16]byte) {
	t.Helper()
	m, f, ap := multicastDispatchFixture(t)
	evidence := readNativeChecksumAdapterOracle(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3})
	m.known[ap.ID], m.config = ap, cfg
	index := -1
	for i, s := range cfg.Services {
		if s.Enabled {
			index = i
			break
		}
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if index < 0 {
		t.Fatal("native source fixture has no enabled service")
	}
	before := cfg
	before.Services = append([]Service(nil), cfg.Services...)
	before.Services[index].Enabled = false
	expected, err := m.nativeConfigurationChecksum(ap, before)
	if err != nil {
		t.Fatal(err)
	}
	next := before
	next.Services = append([]Service(nil), before.Services...)
	next.Services[index].Deleting = true
	next.Version++
	m.mu.Lock()
	for radio, slot := range m.assignments[ap.ID][cfg.Services[index].ID] {
		if m.owned[ap.ID] == nil {
			m.owned[ap.ID] = map[uint8]map[uint8]bool{}
		}
		if m.owned[ap.ID][slot] == nil {
			m.owned[ap.ID][slot] = map[uint8]bool{}
		}
		m.owned[ap.ID][slot][radio] = true
	}
	err = m.persistConfigLocked(next, managementAPEvent)
	m.mu.Unlock()
	if err != nil {
		t.Fatal("native deletion publication", err)
	}
	after, err := m.nativeConfigurationChecksum(ap, next)
	if err != nil || after == expected {
		t.Fatal("fixture does not distinguish pre/post deletion sources", err)
	}
	return m, f, ap, next, expected
}

func TestNativeDeleteChecksumIsStoredBeforeACKAndSurvivesServiceRemoval(t *testing.T) {
	m, f, ap, cfg, expected := nativeDeletionChecksumFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release := holdInterleaveACK(t, f)
	done, finished := make(chan error, 1), make(chan struct{})
	go func() { defer close(finished); done <- m.deleteUnboundWLANs(ctx, ap) }()
	defer func() { cancel(); <-finished }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("DELETE not submitted")
	}
	for {
		m.mu.Lock()
		s := m.checksumSources[ap.ID]
		ready := s != nil && !s.Pending && s.Ready
		timer := m.checksumTimers[ap.ID]
		armed := timer != nil && timer.Pending != nil
		m.mu.Unlock()
		if armed {
			t.Fatal("WLAN worker armed before its packet ACK/drain")
		}
		if ready {
			break
		}
		select {
		case <-time.After(time.Millisecond):
		case <-ctx.Done():
			t.Fatal("checksum DB was not updated before ACK")
		}
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "config-checksums.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string][16]byte
	if err := json.Unmarshal(b, &stored); err != nil || stored[ap.ID] != expected {
		t.Fatal("desired DB did not retain pre-delete source", err)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("delete did not drain")
	}
	m.commitAP(ctx, ap, cfg)
	m.finishDeletions()
	if len(m.config.Services) != len(cfg.Services)-1 {
		t.Fatal("service record was not removed")
	}
	m.commitAP(ctx, ap, m.snapshot())
	expireChecksumTimers(t, m)
	values := checksumWireValues(f)
	if len(values) != 1 || values[0] != expected {
		t.Fatal("packet worker recalculated from post-delete DB", values, expected)
	}
}

func TestNativeDeleteChecksumLaterProducerReplacesPendingPayload(t *testing.T) {
	m, f, ap, cfg, before := nativeDeletionChecksumFixture(t)
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	if err := m.deleteUnboundWLANs(ctx, ap); err != nil {
		t.Fatal(err)
	}
	m.commitAP(ctx, ap, cfg)
	m.mu.Lock()
	first := m.checksumTimers[ap.ID].First
	m.mu.Unlock()
	// A later native WLAN producer writes from the current DB, even when the
	// surviving service's values happen to be unchanged by that operation.
	if !m.dirtyWLANConfiguration(ap, generation) {
		t.Fatal("producer superseded")
	}
	after, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil || after == before {
		t.Fatal(err)
	}
	m.commitAP(ctx, ap, cfg)
	m.mu.Lock()
	pending := m.checksumTimers[ap.ID]
	if pending.Pending == nil || pending.Pending.Sum != after || pending.First != first {
		m.mu.Unlock()
		t.Fatal("later DB producer did not replace/coalesce payload")
	}
	m.mu.Unlock()
	expireChecksumTimers(t, m)
	if got := checksumWireValues(f); len(got) != 1 || got[0] != after {
		t.Fatal("old checksum source survived later update", got)
	}
}

func TestNativeDeleteChecksumMissingHistoricalSourceDoesNotClaimNative(t *testing.T) {
	m, _, ap, cfg, _ := nativeDeletionChecksumFixture(t)
	m.mu.Lock()
	s := m.checksumSources[ap.ID]
	s.Pending = false
	for i := range s.Before.Services {
		if !s.Before.Services[i].Deleting && !s.Before.Services[i].Enabled && len(s.Bindings[ap.ID][s.Before.Services[i].ID]) != 0 {
			s.Before.Services[i].NativeWLAN = clonePtr(s.Before.Services[i].NativeWLAN)
			s.Before.Services[i].NativeWLAN.forget(353, 1)
			break
		}
	}
	m.mu.Unlock()
	if _, err := m.nativeConfigurationChecksum(ap, cfg); err != nil {
		t.Fatal("post-delete fixture should be complete", err)
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	_, err := m.nativeChecksumValueLocked(ap, cfg)
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if err == nil {
		t.Fatal("unknown pre-delete source was disguised as native final-state checksum")
	}
}

func TestNativeDeleteChecksumJoinDropsSourceWithoutChangingQueuedTimer(t *testing.T) {
	m, _, ap, cfg, expected := nativeDeletionChecksumFixture(t)
	if err := m.deleteUnboundWLANs(context.Background(), ap); err != nil {
		t.Fatal(err)
	}
	m.commitAP(context.Background(), ap, cfg)
	entry := &cweng.APEntry{MAC: ap.ID, ConnectionTime: ap.ConnectedAt.Add(time.Second), ModelID: ap.ModelID, GeneralCapabilities: ap.GeneralCapabilities, Capabilities: ap.Capabilities, RadioCount: ap.Radios}
	if err := m.UpsertAP(entry, nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	source := m.checksumSources[ap.ID]
	timer := m.checksumTimers[ap.ID]
	valid := timer != nil && timer.Pending != nil && timer.Pending.Sum == expected
	m.mu.Unlock()
	if source != nil || !valid {
		t.Fatal("Join kept old source or altered saved timer payload")
	}
	expectedJoin, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "config-checksums.json"))
	if err != nil {
		t.Fatal(err)
	}
	var desired map[string][16]byte
	if err := json.Unmarshal(raw, &desired); err != nil || desired[ap.ID] != expectedJoin || expectedJoin == expected {
		t.Fatal("Join did not update desired DB before a later master report", err, desired[ap.ID], expectedJoin)
	}

}

func TestNativeDeleteChecksumRoleChangeCannotKeepOldWLANContribution(t *testing.T) {
	m, _, ap, cfg, old := nativeDeletionChecksumFixture(t)
	if err := m.deleteUnboundWLANs(context.Background(), ap); err != nil {
		t.Fatal(err)
	}
	m.commitAP(context.Background(), ap, cfg)
	ap = frequencyRoleAP(5, ap, "parent")
	want, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil || want == old {
		t.Fatal("role fixture does not distinguish the old WLAN contribution", err)
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	got, err := m.nativeChecksumValueLocked(ap, cfg)
	retained := m.checksumSources[ap.ID] != nil
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if err != nil || got != want || retained {
		t.Fatal("new role inherited a historical WLAN checksum", got, want, err)
	}
}

func TestWLANWorkerRRMConsumptionMatchesOriginalInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/wlan-packet-worker-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var oracle struct {
		Rows []struct {
			Scenario       string
			RRM            bool
			Desired, After string
			DeleteType     int `json:"delete_type"`
			Timers         [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &oracle); err != nil || len(oracle.Rows) < 6 {
		t.Fatal(err)
	}
	for _, row := range oracle.Rows {
		if row.DeleteType != 0 || row.Scenario != "" {
			continue
		}
		m, f, ap := multicastDispatchFixture(t)
		evidence := readNativeChecksumAdapterOracle(t)
		m.inventoryMu.Lock()
		m.mu.Lock()
		ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{Cap43: true, Cap63: true, RadioMask: 3})
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		final, err := m.nativeConfigurationChecksum(ap, cfg)
		if err != nil {
			t.Fatal(err)
		}
		value, err := hex.DecodeString(row.Desired)
		if err != nil || len(value) != 16 {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.known[ap.ID], m.config = ap, cfg
		m.checksumSources = map[string]*nativeChecksumDatabaseSnapshot{ap.ID: {AP: ap, Ready: true, Sum: [16]byte(value), Final: final}}
		if row.RRM {
			m.rrmJobs["running"] = RRMJob{State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}}
			m.wlanPacketStateLocked(ap).RRM = true
		}
		m.requestWLANChecksumTimerLocked(ap)
		m.mu.Unlock()
		m.commitAP(context.Background(), ap, cfg)
		m.mu.Lock()
		timer := m.checksumTimers[ap.ID]
		armed := timer != nil && timer.Pending != nil
		_, requested := m.checksumRequests[ap.ID]
		delete(m.rrmJobs, "running")
		m.wlanPacketStateLocked(ap).RRM = false
		m.mu.Unlock()
		if armed != (len(row.Timers) != 0) || requested || row.After != "ffff000000" {
			t.Fatal("native drain/consumption differs", row, armed, requested)
		}
		m.commitAP(context.Background(), ap, cfg)
		expireChecksumTimers(t, m)
		if got := checksumWireValues(f); len(got) != len(row.Timers) || len(got) > 0 && got[0] != [16]byte(value) {
			t.Fatal("RRM finish revived consumed flag or changed DB payload", got, row)
		}
	}
}

func TestWLANWorkerRRMConsumedFlagSurvivesOlderTimerExpiry(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	armTestChecksum(t, m, ap, Config{}, time.Unix(100, 0))
	m.mu.Lock()
	old := m.checksumTimers[ap.ID].Pending.Sum
	m.rrmJobs["running"] = RRMJob{State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}}
	m.wlanPacketStateLocked(ap).RRM = true
	m.mu.Unlock()
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.dirtyWLANConfiguration(ap, generation)
	m.commitAP(ctx, ap, Config{})
	m.mu.Lock()
	delete(m.rrmJobs, "running")
	m.wlanPacketStateLocked(ap).RRM = false
	timer := m.checksumTimers[ap.ID]
	if timer.Pending == nil || timer.Pending.Sum != old || timer.Suppressed == nil {
		m.mu.Unlock()
		t.Fatal("RRM drain changed older timer or failed to consume new flag")
	}
	m.mu.Unlock()
	expireChecksumTimers(t, m)
	m.commitAP(ctx, ap, Config{})
	if got := checksumWireValues(f); len(got) != 1 || got[0] != old {
		t.Fatal("older expiry revived RRM-consumed checksum", got)
	}
}

func TestChecksumMulticastTimerDoesNotConsumeWLANDrain(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1", Enabled: true}})
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.dirtyWLANConfiguration(ap, generation)
	m.applyMulticastGroups(ctx, ap, cfg)
	m.mu.Lock()
	first, due := m.checksumTimers[ap.ID].First, m.checksumTimers[ap.ID].Due
	requested := m.checksumRequests[ap.ID].Equal(ap.ConnectedAt)
	m.mu.Unlock()
	if !requested {
		t.Fatal("independent multicast producer consumed WLAN's pending flag")
	}
	m.commitAP(ctx, ap, cfg)
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	delay := timer.Due.Sub(due)
	_, requested = m.checksumRequests[ap.ID]
	valid := timer.First == first && delay > 2*time.Second && delay < 4*time.Second
	m.mu.Unlock()
	if requested || !valid {
		t.Fatal("WLAN drain did not rearm the existing independent timer", requested, delay)
	}
	expireChecksumTimers(t, m)
	if len(checksumWireValues(f)) != 1 {
		t.Fatal("coalesced producers sent multiple markers")
	}
}

func TestChecksumRRMDirectCommitRemainsIndependentOfMulticastTimer(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1", Enabled: true}})
	m.mu.Lock()
	m.rrmJobs["running"] = RRMJob{State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}}
	m.wlanPacketStateLocked(ap).RRM = true
	m.mu.Unlock()
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.dirtyConfiguration(ap, generation)
	m.applyMulticastGroups(ctx, ap, cfg)
	m.mu.Lock()
	direct := m.checksumDirect[ap.ID].Equal(ap.ConnectedAt)
	armed := m.checksumTimers[ap.ID].Pending != nil
	m.mu.Unlock()
	if !direct || !armed {
		t.Fatal("independent timer consumed RF direct submission", direct, armed)
	}
	m.commitAP(ctx, ap, cfg)
	if len(checksumWireValues(f)) != 1 {
		t.Fatal("RF direct commit waited for multicast timer")
	}
	m.mu.Lock()
	armed = m.checksumTimers[ap.ID].Pending != nil
	settled := m.settled[ap.ID] != ""
	m.mu.Unlock()
	if !armed || !settled {
		t.Fatal("RF completion cancelled another producer's timer or stayed pending")
	}
}

func TestMulticastChangeBypassesRRMOrdinaryReconcilePause(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	cfg := saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.1.1", Enabled: true}})
	m.mu.Lock()
	m.rrmJobs["running"] = RRMJob{State: "collecting", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}}
	m.mu.Unlock()
	m.reconcileAP(context.Background(), ap, cfg)
	deadline := time.Now().Add(2 * time.Second)
	var packets []*capwap.ParsedPacket
	for time.Now().Before(deadline) {
		f.mu.Lock()
		packets = append([]*capwap.ParsedPacket(nil), f.packets...)
		f.mu.Unlock()
		if len(packets) != 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(packets) != 1 {
		t.Fatal("RRM pause dropped independent change or ran ordinary initialization", len(packets))
	}
	found := false
	for _, el := range packets[0].Elements {
		found = found || el.Type == 0x25 && len(el.Value) >= 10 && el.Value[6] == 0 && el.Value[7] == 0x74
	}
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	armed := timer != nil && timer.Pending != nil
	m.mu.Unlock()
	if !found || !armed {
		t.Fatal("independent IGMP producer did not send/arm during collection", found, armed)
	}
}
