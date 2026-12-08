package admin

import (
	"context"
	"fmt"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func checksumReceiptFixture(t *testing.T) (*Manager, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, f, ap := multicastDispatchFixture(t)
	evidence := readNativeChecksumAdapterOracle(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{RadioMask: 3})
	cfg.Services = nil
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	return m, f, ap, cfg
}

func queueChecksumReceipt(t *testing.T, m *Manager, ap cweng.APStatus, cfg Config, second int64) {
	t.Helper()
	ctx, generation, current := m.masterPolicyContext(context.Background(), ap)
	if !current || !m.dirtyWLANConfiguration(ap, generation) {
		t.Fatal("invalid checksum producer epoch")
	}
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	cfg.Services = wlanPolicyServices(cfg.Services)
	version := configurationKey(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, valid := m.submitChecksumCommit(ctx, ap, cfg, cfg, generation, revision, version, false, time.Unix(second, 0))
	if !valid || delivery != nil {
		t.Fatal("native flag did not arm timer", valid, delivery)
	}
}

func runtimeChecksumReceipt(t *testing.T, m *Manager, ap cweng.APStatus, cfg Config, label string) *checksumDelivery {
	t.Helper()
	ctx, generation, current := m.masterPolicyContext(context.Background(), ap)
	if !current || !m.dirtyMasterPolicy(ap, generation, "receipt-runtime", label) {
		t.Fatal("invalid runtime epoch")
	}
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	cfg.Services = wlanPolicyServices(cfg.Services)
	version := configurationKey(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, valid := m.submitChecksumCommit(ctx, ap, cfg, cfg, generation, revision, version, false, time.Unix(120, 0))
	if !valid || delivery == nil {
		t.Fatal("runtime receipt not materialized", valid)
	}
	m.observeChecksumDelivery(delivery)
	return delivery
}

func checksumReceiptBarrier(t *testing.T, m *Manager, ap cweng.APStatus) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ticket, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestChecksumReceiptSharesInflightMarkerAcrossRuntimeMetadata(t *testing.T) {
	m, f, ap, cfg := checksumReceiptFixture(t)
	queueChecksumReceipt(t, m, ap, cfg, 100)
	entered, release := holdInterleaveACK(t, f)
	deliveries := m.fireChecksumTimers(context.Background(), time.Unix(110, 0))
	if len(deliveries) != 1 {
		t.Fatal(deliveries)
	}
	original := deliveries[0]
	m.observeChecksumDelivery(original)
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("marker not sent")
	}
	latest := original
	for i := 0; i < 3; i++ {
		latest = runtimeChecksumReceipt(t, m, ap, cfg, fmt.Sprint(i))
		if latest.ticket != original.ticket || latest.commit.Receipt != original.commit.Receipt {
			t.Fatal("runtime metadata queued another physical marker")
		}
	}
	observer, cancel := context.WithCancel(context.Background())
	cancel()
	m.finishChecksumDelivery(observer, latest)
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err := original.ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	state := m.status[ap.ID+"/configuration-commit"].State
	version := m.applied[ap.ID+"/configuration-commit"]
	settled := m.settled[ap.ID]
	ack := latest.commit.Acknowledged
	m.mu.Unlock()
	if state != "acknowledged" || version != latest.commit.Version || settled == "" || !ack {
		t.Fatal("physical ACK missed latest runtime metadata", state, version, settled, ack)
	}
	if got := checksumWireValues(f); len(got) != 1 {
		t.Fatal("one native attempt became multiple markers", got)
	}
}

func TestChecksumReceiptTerminalOutcomesDoNotInventRuntimeRetry(t *testing.T) {
	for _, outcome := range []string{"acknowledged", "rejected", "failed", "not_applicable"} {
		t.Run(outcome, func(t *testing.T) {
			m, f, ap, cfg := checksumReceiptFixture(t)
			queueChecksumReceipt(t, m, ap, cfg, 100)
			sendCtx := context.Background()
			if outcome == "rejected" {
				f.mu.Lock()
				f.rejectPrivate, f.rejectCount = 0x41, 1
				f.mu.Unlock()
			}
			if outcome == "failed" {
				cancelled, cancel := context.WithCancel(sendCtx)
				cancel()
				sendCtx = cancelled
			}
			if outcome == "not_applicable" {
				m.mu.Lock()
				without := ap
				without.GeneralCapabilities = nil
				m.known[ap.ID] = without
				m.mu.Unlock()
			}
			deliveries := m.fireChecksumTimers(sendCtx, time.Unix(110, 0))
			if len(deliveries) != 1 {
				t.Fatal(deliveries)
			}
			original := deliveries[0]
			m.finishChecksumDelivery(context.Background(), original)
			m.mu.Lock()
			status := m.status[ap.ID+"/configuration-commit"]
			settled := m.settled[ap.ID]
			m.known[ap.ID] = ap
			status.At = status.At.Add(-time.Minute)
			m.status[ap.ID+"/configuration-commit"] = status
			m.mu.Unlock()
			if status.State != outcome || original.commit.Acknowledged != (outcome == "acknowledged") || (settled != "") != (outcome == "acknowledged") {
				t.Fatal("false/missing acknowledgement", status, original.commit.Acknowledged, settled)
			}
			latest := runtimeChecksumReceipt(t, m, ap, cfg, "later")
			if latest.commit.Receipt != original.commit.Receipt {
				t.Fatal("consumed receipt was replaced by runtime-only work")
			}
			checksumReceiptBarrier(t, m, ap)
			m.mu.Lock()
			status = m.status[ap.ID+"/configuration-commit"]
			timer := m.checksumTimers[ap.ID]
			pending := timer.Pending != nil
			m.mu.Unlock()
			want := 0
			if outcome == "acknowledged" || outcome == "rejected" {
				want = 1
			}
			if got := checksumWireValues(f); len(got) != want || status.State != outcome || pending {
				t.Fatal("terminal receipt caused a false retry or success", outcome, status, pending, got)
			}
		})
	}
}

func TestChecksumReceiptOldACKCannotSettleFreshIdenticalProducer(t *testing.T) {
	for _, metadataChange := range []bool{false, true} {
		t.Run(fmt.Sprint(metadataChange), func(t *testing.T) {
			m, f, ap, cfg := checksumReceiptFixture(t)
			queueChecksumReceipt(t, m, ap, cfg, 100)
			entered, release := holdInterleaveACK(t, f)
			deliveries := m.fireChecksumTimers(context.Background(), time.Unix(110, 0))
			original := deliveries[0]
			m.observeChecksumDelivery(original)
			var packet *capwap.ParsedPacket
			select {
			case packet = <-entered:
			case <-time.After(time.Second):
				t.Fatal("marker not sent")
			}
			if metadataChange {
				queueChecksumReceipt(t, m, ap, cfg, 120)
			} else {
				ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
				p := original.commit
				if delivery, valid := m.submitChecksumCommit(ctx, ap, cfg, cfg, generation, p.Revision, p.Version, true, time.Unix(120, 0)); !valid || delivery != nil {
					t.Fatal("fresh identical native event not armed")
				}
			}
			m.mu.Lock()
			next := m.checksumTimers[ap.ID].Pending
			m.mu.Unlock()
			if next == nil || next.Sum != original.commit.Sum || next.Receipt == original.commit.Receipt {
				t.Fatal("genuine DB producer collapsed into an older receipt")
			}
			f.mu.Lock()
			f.dropACK = false
			f.mu.Unlock()
			release(packet)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := original.ticket.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			state := m.status[ap.ID+"/configuration-commit"].State
			settled := m.settled[ap.ID]
			stillPending := m.checksumTimers[ap.ID].Pending == next
			m.mu.Unlock()
			if state != "queued" || settled != "" || !stillPending {
				t.Fatal("old ACK consumed fresh producer", state, settled, stillPending)
			}
			expireChecksumTimers(t, m)
			if got := checksumWireValues(f); len(got) != 2 || got[0] != got[1] {
				t.Fatal("fresh same-value event lost its native marker", got)
			}
		})
	}
}

func TestChecksumReceiptFailureDoesNotTriggerRRMRestoration(t *testing.T) {
	for _, outcome := range []string{"rejected", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			m, f, ap, cfg := checksumReceiptFixture(t)
			queueChecksumReceipt(t, m, ap, cfg, 100)
			f.mu.Lock()
			f.rejectPrivate, f.rejectCount = 0x41, 1
			f.mu.Unlock()
			sendCtx := context.Background()
			if outcome == "failed" {
				cancelled, cancel := context.WithCancel(sendCtx)
				cancel()
				sendCtx = cancelled
			}
			for _, delivery := range m.fireChecksumTimers(sendCtx, time.Unix(110, 0)) {
				m.finishChecksumDelivery(context.Background(), delivery)
			}
			m.mu.Lock()
			generation := m.masterPolicyGenerations[ap.ID]
			m.rrmJobs["receipt"] = RRMJob{ID: "receipt", Rule: rrmRFRule(), State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}, AppliedSignature: wirelessConfigKey(cfg), Updated: time.Now().Add(-time.Second)}
			m.mu.Unlock()
			m.tickRRM(time.Now())
			m.mu.Lock()
			job := m.rrmJobs["receipt"]
			after := m.masterPolicyGenerations[ap.ID]
			state := m.status[ap.ID+"/configuration-commit"].State
			m.mu.Unlock()
			if job.State != "failed" || state != outcome || after != generation {
				t.Fatal("negative marker response manufactured RF restore", job.State, state, after, generation)
			}
			checksumReceiptBarrier(t, m, ap)
			want := 1
			if outcome == "failed" {
				want = 0
			}
			if len(checksumWireValues(f)) != want || len(rrmRFOperations(f)) != 0 {
				t.Fatal("RRM diagnostic failure generated more wire operations")
			}
		})
	}
}
