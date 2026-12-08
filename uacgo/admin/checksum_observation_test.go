package admin

import (
	"context"
	"encoding/hex"
	"testing"
	"time"
)

func TestChecksumObservationDoesNotInventInitialProducer(t *testing.T) {
	for _, report := range []string{"", "malformed", "00000000000000000000000000000000", "matching"} {
		t.Run(report, func(t *testing.T) {
			m, f, ap, cfg := checksumReceiptFixture(t)
			sum, err := m.nativeConfigurationChecksum(ap, cfg)
			if err != nil {
				t.Fatal(err)
			}
			ap.MultiLinkChecksum = report
			want := "waiting_report"
			if report == "matching" {
				ap.MultiLinkChecksum = hex.EncodeToString(sum[:])
				want = "verified"
			}
			m.mu.Lock()
			m.known[ap.ID] = ap
			m.mu.Unlock()
			for i := 0; i < 3; i++ {
				m.commitAP(context.Background(), ap, cfg)
			}
			m.mu.Lock()
			status := m.status[ap.ID+"/configuration-commit"]
			timer := m.checksumTimers[ap.ID]
			ack, pending, settled := timer.Last.Acknowledged, timer.Pending != nil, m.settled[ap.ID] != ""
			m.mu.Unlock()
			checksumReceiptBarrier(t, m, ap)
			if status.State != want || ack || pending || settled != (want == "verified") || len(checksumWireValues(f)) != 0 {
				t.Fatal("observation invented send/ACK or missed report proof", status, ack, pending, settled)
			}
			if want == "waiting_report" {
				// The report changes without a new master, configuration or batch revision.
				ap.MultiLinkChecksum = hex.EncodeToString(sum[:])
				m.mu.Lock()
				m.known[ap.ID] = ap
				m.mu.Unlock()
				m.commitAP(context.Background(), ap, cfg)
				m.mu.Lock()
				status = m.status[ap.ID+"/configuration-commit"]
				ack, settled = m.checksumTimers[ap.ID].Last.Acknowledged, m.settled[ap.ID] != ""
				m.mu.Unlock()
				if status.State != "verified" || ack || !settled {
					t.Fatal("same-version report failed to settle distinctly from ACK", status, ack, settled)
				}
			}
			// A real native producer must still send even after matching-report settlement.
			queueChecksumReceipt(t, m, ap, cfg, 100)
			expireChecksumTimers(t, m)
			if len(checksumWireValues(f)) != 1 {
				t.Fatal("report equality consumed a real producer")
			}
		})
	}
}

func TestChecksumObservationRejectsOldSessionReport(t *testing.T) {
	m, _, ap, cfg := checksumReceiptFixture(t)
	sum, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ap.MultiLinkChecksum = hex.EncodeToString(sum[:])
	newer := ap
	newer.ConnectedAt = newer.ConnectedAt.Add(time.Second)
	m.mu.Lock()
	m.known[ap.ID] = newer
	if m.checksumReportMatchesLocked(ap, sum) {
		t.Fatal("new transport report verified old transport")
	}
	m.mu.Unlock()
}

func TestChecksumCommitRejectsSnapshotBeforeMeshLocalDBWrite(t *testing.T) {
	m, f, ap, cfg := checksumReceiptFixture(t)
	cfg.Mesh = &MeshConfig{Enabled: true}
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	old := m.snapshot()
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	p := &meshRuntimePlan{ap: ap, cfg: old, master: meshMasterSnapshot{Role: 3}}
	err := m.persistMeshMasterSwitchLocked(p)
	unchangedEpoch := m.masterPolicyGenerations[ap.ID] == generation
	m.mu.Unlock()
	if err != nil || !unchangedEpoch {
		t.Fatal("native local write changed master epoch", err)
	}
	version := configurationKey(configurationCommitSnapshot{old, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, current := m.submitChecksumCommit(ctx, ap, old, old, generation, revision, version, true, time.Unix(100, 0))
	if current || delivery != nil {
		t.Fatal("stale snapshot crossed atomic checksum boundary")
	}
	m.commitAP(ctx, ap, old)
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	m.mu.Unlock()
	if timer != nil || len(checksumWireValues(f)) != 0 {
		t.Fatal("old snapshot mutated checksum state")
	}
}

func TestChecksumSnapshotUsesCurrentNativeProvenance(t *testing.T) {
	m, _, ap := multicastDispatchFixture(t)
	evidence := readNativeChecksumAdapterOracle(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{RadioMask: 3, MLO: true, Cap63: true})
	for i := range cfg.Services {
		cfg.Services[i].NativeWLAN = clonePtr(cfg.Services[i].NativeWLAN)
		cfg.Services[i].NativeWLAN.MLOKnown = true
		cfg.Services[i].NativeWLAN.MLO = 2 // Both raw 2 and 3 expose the same false policy boolean.
		if cfg.Services[i].Options != nil {
			cfg.Services[i].Options = clonePtr(cfg.Services[i].Options)
			cfg.Services[i].Options.MLO = false
		}
	}
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	old := m.snapshot()
	before, err := m.nativeConfigurationChecksum(ap, old)
	if err != nil {
		t.Fatal(err)
	}
	next := cfg
	next.Services = append([]Service(nil), cfg.Services...)
	for i := range next.Services {
		next.Services[i].NativeWLAN = clonePtr(next.Services[i].NativeWLAN)
		next.Services[i].NativeWLAN.MLO = 3
	}
	if configurationDispatchKey(old) != configurationDispatchKey(next) {
		t.Fatal("fixture changed wire policy")
	}
	m.mu.Lock()
	m.config = next
	m.mu.Unlock()
	after, err := m.nativeConfigurationChecksum(ap, next)
	if err != nil || before == after {
		t.Fatal("fixture failed to distinguish retained native source", err)
	}
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	if !m.dirtyWLANConfiguration(ap, generation) {
		t.Fatal("invalid producer epoch")
	}
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	version := configurationKey(configurationCommitSnapshot{old, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, current := m.submitChecksumCommit(ctx, ap, old, old, generation, revision, version, false, time.Unix(100, 0))
	if !current || delivery != nil {
		t.Fatal("producer failed to arm")
	}
	m.mu.Lock()
	sum := m.checksumTimers[ap.ID].Pending.Sum
	m.mu.Unlock()
	if sum != after {
		t.Fatal("old snapshot rolled native provenance back", sum, after)
	}
}

func TestChecksumObservationMeshWriteBeforeCompletion(t *testing.T) {
	m, _, ap, cfg := checksumReceiptFixture(t)
	cfg.Mesh = &MeshConfig{Enabled: true}
	sum, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ap.MultiLinkChecksum = hex.EncodeToString(sum[:])
	m.mu.Lock()
	m.config = cfg
	m.known[ap.ID] = ap
	m.mu.Unlock()
	old := m.snapshot()
	ctx, generation, _ := m.masterPolicyContext(context.Background(), ap)
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	version := configurationKey(configurationCommitSnapshot{old, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, current := m.submitChecksumCommit(ctx, ap, old, old, generation, revision, version, false, time.Unix(100, 0))
	if !current || delivery == nil || delivery.commit.Receipt.Outcome != "verified" {
		t.Fatal("expected local report confirmation")
	}
	m.mu.Lock()
	err = m.persistMeshMasterSwitchLocked(&meshRuntimePlan{ap: ap, cfg: old, master: meshMasterSnapshot{Role: 3}})
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m.finishChecksumDelivery(ctx, delivery)
	m.mu.Lock()
	settled := m.settled[ap.ID]
	_, settling := m.settling[ap.ID]
	m.mu.Unlock()
	if settled != "" || settling {
		t.Fatal("completion after Mesh DB write settled an old snapshot")
	}
}
