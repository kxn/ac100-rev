package admin

import (
	"context"
	"testing"
	"time"
	"uacgo/capwap"
)

// Stop a real loopback AP ACK at the point where a native master callback
// can invalidate the configuration while the Go producer is still waiting.
func holdInterleaveACK(t *testing.T, f *deferredAP) (<-chan *capwap.ParsedPacket, func(*capwap.ParsedPacket)) {
	t.Helper()
	entered := make(chan *capwap.ParsedPacket, 1)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) { entered <- p }
	f.mu.Unlock()
	return entered, func(p *capwap.ParsedPacket) {
		f.mu.Lock()
		f.onCommand = nil
		f.mu.Unlock()
		ack, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
		ack.Control.SeqNum = p.Control.SeqNum
		ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
		if _, err := f.conn.Write(ack.Assemble()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMasterInterleaveLateRadioACKCannotConsumeChangedMaster(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx, _, _ = m.masterPolicyContext(ctx, ap)
	entered, release := holdInterleaveACK(t, f)
	done := make(chan struct{})
	go func() { defer close(done); m.reconcileRadio(ctx, ap, cfg.Radios[0], cfg) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("radio did not reach AP")
	}
	m.masterTimeSyncNeeded(ap)
	m.resyncConfiguration(ap)
	release(packet)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old radio did not finish")
	}
	m.mu.Lock()
	stale := m.applied[ap.ID+"/radio:1"]
	m.mu.Unlock()
	if stale != "" {
		t.Fatal("late radio ACK overwrote changed-master invalidation")
	}
	m.reconcileAP(context.Background(), ap, cfg)
	count := 0
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x404 {
			count++
		}
	}
	if count != 2 {
		t.Fatal("new master missed radio replay", count)
	}
}

func TestMasterInterleaveResyncInvalidatesAlreadyWokenBatch(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	m.masterTimeSyncNeeded(ap)
	ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
	// OnMaster wakes the manager before OnConfigurationResync is called.
	// A worker that wakes in between must not survive the latter callback.
	m.resyncConfiguration(ap)
	m.applyReporting(ctx, ap, cfg)
	m.applyMobility(ctx, ap, cfg)
	m.commitAP(ctx, ap, cfg)
	c, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(c, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	if got := sendTimingEvents(f); len(got) != 0 {
		t.Fatal("pre-resync batch still sent controls/commit", got)
	}
}

func TestMasterInterleaveLateWLANACKCannotConsumeChangedMaster(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// Install once, then invalidate only WLAN. Existing working-channel
	// notices and all preceding phases are drained before withholding ACK.
	m.reconcileAP(ctx, ap, cfg)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	delete(m.applied, ap.ID+"/office")
	m.mu.Unlock()
	entered, release := holdInterleaveACK(t, f)
	done := make(chan struct{})
	go func() { defer close(done); m.reconcileAP(ctx, ap, cfg) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("WLAN did not reach AP")
	}
	if packet.Control.MsgType != capwap.MsgIe1 {
		t.Fatal("held another producer", packet.Control.MsgType)
	}
	m.masterTimeSyncNeeded(ap)
	m.resyncConfiguration(ap)
	release(packet)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old WLAN did not finish")
	}
	m.mu.Lock()
	stale := m.applied[ap.ID+"/office"]
	m.mu.Unlock()
	if stale != "" {
		t.Fatal("late WLAN ACK overwrote changed-master invalidation")
	}
	m.reconcileAP(ctx, ap, cfg)
	count := 0
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x400 {
			count++
		}
	}
	if count != 3 {
		t.Fatal("new master missed WLAN replay", count)
	}
}

func TestMasterInterleaveLateAuxiliaryACKCannotConsumeInvalidation(t *testing.T) {
	for _, kind := range []string{"rates", "vlan-pool:1"} {
		for _, invalidate := range []string{"changed-master", "standby", "reconnect", "rrm-restore"} {
			t.Run(kind+"/"+invalidate, func(t *testing.T) {
				m, _, f, ap, cfg := sendTimingFixture(t)
				ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 0, 1<<2)
				ap.SubCapabilities = map[uint16]uint32{0x5f: 8}
				p := defaultRatePolicy()
				cfg.Rates = &p
				cfg.VLANPools = []VLANPool{{ID: 1, Name: "test", VLANs: "10-20"}}
				m.mu.Lock()
				m.known[ap.ID], m.config = ap, cfg
				m.mu.Unlock()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				ctx, _, _ = m.masterPolicyContext(ctx, ap)
				entered, release := holdInterleaveACK(t, f)
				done := make(chan struct{})
				go func() {
					defer close(done)
					if kind == "rates" {
						m.applyRates(ctx, ap, cfg)
					} else {
						m.applyPools(ctx, ap, cfg)
					}
				}()
				var packet *capwap.ParsedPacket
				select {
				case packet = <-entered:
				case <-ctx.Done():
					t.Fatal("no auxiliary request")
				}
				switch invalidate {
				case "changed-master":
					m.masterTimeSyncNeeded(ap)
					m.resyncConfiguration(ap)
				case "standby":
					standby := ap
					standby.GeneralCapabilities = append([]uint32(nil), ap.GeneralCapabilities...)
					standby.GeneralCapabilities[0] |= 1 << 4
					standby.MultiLinkSet, standby.MultiLink = true, 0
					m.observeAPState(standby)
				case "reconnect":
					fresh := ap
					fresh.ConnectedAt = ap.ConnectedAt.Add(time.Second)
					m.observeAPState(fresh)
				case "rrm-restore":
					m.mu.Lock()
					m.invalidateRadioSettingsLocked(ap.ID)
					m.mu.Unlock()
				}
				release(packet)
				select {
				case <-done:
				case <-ctx.Done():
					t.Fatal("auxiliary ACK did not finish")
				}
				m.mu.Lock()
				stale := m.applied[ap.ID+"/"+kind]
				m.mu.Unlock()
				if stale != "" {
					t.Fatal("old auxiliary completion overwrote invalidation", kind, invalidate)
				}
			})
		}
	}
}

func TestMasterInterleaveRRMRestoreCancelsPreviousSettlement(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	m.mu.Lock()
	if m.settled[ap.ID] == "" {
		m.mu.Unlock()
		t.Fatal("no initially acknowledged batch")
	}
	m.invalidateRadioSettingsLocked(ap.ID)
	_, pending := m.settling[ap.ID]
	settled := m.settled[ap.ID]
	m.mu.Unlock()
	if pending || settled != "" {
		t.Fatal("measurement restoration retained an earlier commit's settlement")
	}
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	count := 0
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x41 {
			count++
		}
	}
	if count != 2 {
		t.Fatal("RF/WLAN restoration has no fresh batch marker", count)
	}
}

func TestMasterInterleaveObsoleteMeshCannotClaimNewCredentials(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 1<<12)
	cfg.Mesh = &MeshConfig{Enabled: true, SSID: "isolated-test", Key: "test-key-only"}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.status[ap.ID+"/mesh-network"] = ApplyStatus{State: "acknowledged"}
	m.mu.Unlock()
	ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
	m.masterTimeSyncNeeded(ap)
	m.applyMesh(ctx, ap, cfg)
	c, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(c, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	version := m.meshCredentialVersions[ap.ID]
	m.mu.Unlock()
	if version != "" || len(sendTimingEvents(f)) != 0 {
		t.Fatal("obsolete mesh producer claimed credentials it never submitted", version)
	}
}
