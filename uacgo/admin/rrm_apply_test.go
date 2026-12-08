package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func rrmRFRule() RRMRule {
	rule := defaultRRMRule()
	rule.Channel, rule.Power = true, true
	return rule
}

func rrmRFSubmissionFixture(t *testing.T, mask int) (*Manager, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, f, ap, _ := wlanStreamFixture(t)
	ap.Radios = 3
	ap.GeneralCapabilities = []uint32{0, 1 << 11}
	ap.Capabilities = []cweng.RadioCapability{{RadioID: 1, Band: "5 GHz", MaxSSID: 1, Channels: []int{36}}, {RadioID: 2, Band: "5 GHz", MaxSSID: 1, Channels: []int{149}}, {RadioID: 3, Band: "2.4 GHz", MaxSSID: 1, Channels: []int{1}}}
	cfg := Config{}
	for g, id := range []uint8{3, 1, 2} {
		on := mask&(1<<g) != 0
		channel := []int{1, 36, 149}[g]
		cfg.Radios = append(cfg.Radios, RadioSetting{AP: ap.ID, Radio: id, Enabled: &on, Channel: &channel})
	}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.config = cfg
	m.rrmJobs["native"] = RRMJob{ID: "native", Rule: rrmRFRule(), State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}, AppliedSignature: wirelessConfigKey(cfg), before: &cfg}
	m.mu.Unlock()
	return m, f, ap, cfg
}

func rrmRFOperations(f *deferredAP) [][2]uint8 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var got [][2]uint8
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if el.Type == 0x1f {
				got = append(got, [2]uint8{el.Value[0], el.Value[1]})
			}
		}
	}
	return got
}

func TestRRMRFSubmissionMatchesNativeGroupsAndEndBoundary(t *testing.T) {
	raw, err := os.ReadFile("../../docs/rrm-rf-submission-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rows []struct {
			Mask    int  `json:"groups_mask"`
			Failure bool `json:"rf_failure"`
			Radios  []uint8
			Trace   [][]any
		}
	}
	if err = json.Unmarshal(raw, &fixture); err != nil || len(fixture.Rows) != 14 {
		t.Fatal("missing native RF coordinator executions", err)
	}
	for _, row := range fixture.Rows {
		if row.Failure {
			continue
		} // Native RF-producer failure is a different boundary from an AP negative ACK.
		t.Run(fmt.Sprint(row.Mask), func(t *testing.T) {
			m, f, ap, cfg := rrmRFSubmissionFixture(t, row.Mask)
			entered, release := holdInterleaveACK(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			selected := m.submitRRMRadioPlan(ctx, ap, cfg, cfg)
			var first *capwap.ParsedPacket
			select {
			case first = <-entered:
			case <-ctx.Done():
				t.Fatal("first RF not transmitted")
			}
			m.mu.Lock()
			state := m.wlanPackets[ap.ID]
			ended := !state.RRM && state.LastSend
			flight := state.Stream
			allQueued := len(selected) == len(row.Radios)
			for _, radio := range row.Radios {
				allQueued = allQueued && m.status[ap.ID+"/radio:"+fmt.Sprint(radio)].State == "applying"
			}
			m.mu.Unlock()
			if !allQueued || !ended || flight == nil {
				t.Fatal("end callback waited for ACK or missed queued RFs", allQueued, ended)
			}
			// Reconciliation or an observer deadline cannot repost an accepted native producer.
			cancelled, stop := context.WithCancel(ctx)
			stop()
			m.submitRRMRadioPlan(cancelled, ap, cfg, cfg)
			f.mu.Lock()
			f.dropACK = false
			f.mu.Unlock()
			release(first)
			select {
			case <-flight.Done:
				if flight.Error != nil {
					t.Fatal(flight.Error)
				}
			case <-ctx.Done():
				t.Fatal("RRM WLAN tail stalled")
			}
			barrier, err := m.engine.QueueAP(ctx, ap, 7, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = barrier.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			var want [][2]uint8
			for _, radio := range row.Radios {
				want = append(want, [2]uint8{radio, 2}, [2]uint8{radio, 1})
			}
			if got := rrmRFOperations(f); !reflect.DeepEqual(got, want) {
				t.Fatal("native group/RF order differs", got, want)
			}
			if got := multicastPacketTypes(f); !reflect.DeepEqual(got, []uint16{0x71, 0x73}) {
				t.Fatal("native RRM-end tail missing", got)
			}
		})
	}
}

func TestRRMRFNegativeACKDoesNotRecoverOrRepeatSubmission(t *testing.T) {
	m, f, ap, cfg := rrmRFSubmissionFixture(t, 7)
	entered, _ := holdInterleaveACK(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m.submitRRMRadioPlan(ctx, ap, cfg, cfg)
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-ctx.Done():
		t.Fatal("RF not sent")
	}
	m.mu.Lock()
	flight := m.wlanPackets[ap.ID].Stream
	m.mu.Unlock()
	f.mu.Lock()
	f.dropACK = false
	f.onCommand = nil
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = first.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 1}}}
	_, _ = f.conn.Write(ack.Assemble())
	select {
	case <-flight.Done:
	case <-ctx.Done():
		t.Fatal("negative RF ACK stopped subsequent RFs")
	}
	barrier, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = barrier.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	got := m.status[ap.ID+"/radio:3"]
	generation := m.masterPolicyGenerations[ap.ID]
	// Model the planned RF observations so job completion sees this diagnostic.
	job := m.rrmJobs["native"]
	job.Updated = time.Now().Add(-time.Second)
	job.Changes = nil // Native restoration includes RFs even when no algorithm delta was produced.
	m.rrmJobs["native"] = job
	m.mu.Unlock()
	if got.State != "rejected" {
		t.Fatal("negative OFF response hidden by positive ON", got)
	}
	m.tickRRM(time.Now())
	m.mu.Lock()
	after := m.masterPolicyGenerations[ap.ID]
	jobState := m.rrmJobs["native"].State
	m.mu.Unlock()
	if after != generation || jobState != "failed" {
		t.Fatal("RRM rejection manufactured a restore epoch", after, generation, jobState)
	}
	m.submitRRMRadioPlan(ctx, ap, cfg, cfg)
	if len(rrmRFOperations(f)) != 6 {
		t.Fatal("negative response added ON recovery or another RF batch", rrmRFOperations(f))
	}
}

func TestRRMChecksumGateUsesNativeRFBitNotJobState(t *testing.T) {
	m, _, ap, _ := rrmRFSubmissionFixture(t, 7)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, phase := range []string{"preparing", "collecting", "applying", "completed"} {
		job := m.rrmJobs["native"]
		job.State = phase
		m.rrmJobs["native"] = job
		if m.rrmChecksumSuppressedLocked(ap) {
			t.Fatal("business job set native is_rrm", phase)
		}
	}
	state := m.wlanPacketStateLocked(ap)
	state.RRM = true
	if !m.rrmChecksumSuppressedLocked(ap) {
		t.Fatal("native RF bit not consumed")
	}
	replacement := ap
	replacement.ConnectedAt = replacement.ConnectedAt.Add(time.Second)
	if m.rrmChecksumSuppressedLocked(replacement) {
		t.Fatal("native RF bit escaped its AP connection")
	}
	state.RRM = false
	if m.rrmChecksumSuppressedLocked(ap) {
		t.Fatal("cleared RF bit stayed active")
	}
}

func TestRRMRFEndArmsNativeChecksumWithoutImmediateMarker(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	evidence := readNativeChecksumAdapterOracle(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, evidence, nativeChecksumAdapterRow{RadioMask: 3})
	cfg.Services = nil
	m.known[ap.ID], m.config = ap, cfg
	m.rrmJobs["native"] = RRMJob{ID: "native", Rule: rrmRFRule(), State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}, AppliedSignature: wirelessConfigKey(cfg), before: &cfg}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	want, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m.submitRRMRadioPlan(ctx, ap, cfg, cfg)
	m.mu.Lock()
	flight := m.wlanPackets[ap.ID].Stream
	m.mu.Unlock()
	if flight != nil {
		select {
		case <-flight.Done:
			if flight.Error != nil {
				t.Fatal(flight.Error)
			}
		case <-ctx.Done():
			t.Fatal("native RRM end stalled")
		}
	}
	barrier, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = barrier.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if got := checksumWireValues(f); len(got) != 0 {
		t.Fatal("checksum_update(...,0) became an immediate packet", got)
	}
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	queued := timer != nil && timer.Pending != nil && timer.Pending.Sum == want
	busy := m.rrmChecksumSuppressedLocked(ap)
	phase := m.rrmJobs["native"].State
	m.mu.Unlock()
	if !queued || busy || phase != "applying" {
		t.Fatal("timer incorrectly tied to business ACK phase", queued, busy, phase)
	}
	expireChecksumTimers(t, m)
	if got := checksumWireValues(f); len(got) != 1 || got[0] != want {
		t.Fatal("native RRM end digest differs", got, want)
	}
}

func TestRRMRFLateCompletionsDoNotConsumeNewEpoch(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprint(replace), func(t *testing.T) {
			m, f, ap, cfg := rrmRFSubmissionFixture(t, 7)
			entered, release := holdInterleaveACK(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			ctx, _, _ = m.masterPolicyContext(ctx, ap)
			m.submitRRMRadioPlan(ctx, ap, cfg, cfg)
			var first *capwap.ParsedPacket
			select {
			case first = <-entered:
			case <-ctx.Done():
				t.Fatal("RF not sent")
			}
			m.mu.Lock()
			if replace {
				next := ap
				next.ConnectedAt = next.ConnectedAt.Add(time.Second)
				m.known[ap.ID] = next
			} else {
				m.invalidateMasterPolicyLocked(ap.ID)
			}
			for _, radio := range []uint8{1, 2, 3} {
				m.status[ap.ID+"/radio:"+fmt.Sprint(radio)] = ApplyStatus{State: "queued-for-current-owner"}
			}
			m.mu.Unlock()
			f.mu.Lock()
			f.dropACK = false
			f.mu.Unlock()
			release(first)
			barrier, err := m.engine.QueueAP(ctx, ap, 7, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = barrier.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			for _, radio := range []uint8{1, 2, 3} {
				if state := m.status[ap.ID+"/radio:"+fmt.Sprint(radio)].State; state != "queued-for-current-owner" {
					m.mu.Unlock()
					t.Fatal("late ACK consumed newer owner", state)
				}
			}
			m.mu.Unlock()
			if selected := m.submitRRMRadioPlan(ctx, ap, cfg, cfg); selected != nil {
				t.Fatal("stale producer retargeted a new epoch", selected)
			}
		})
	}
}

func TestRRMCompletionUsesSubmittedRFsAndCommitPolicyView(t *testing.T) {
	m, _, ap, cfg := rrmRFSubmissionFixture(t, 7)
	cfg.Services = []Service{{ID: "provenance", SSID: "Retained", Security: "open", NativeWLAN: &NativeWLANState{MLOKnown: true}}}
	active := cfg
	active.Services = wlanPolicyServices(active.Services)
	m.mu.Lock()
	m.config = cfg
	job := m.rrmJobs["native"]
	job.Updated = time.Now().Add(-time.Second)
	job.AppliedSignature = wirelessConfigKey(cfg)
	job.submissions = map[string]*rrmRFSubmission{ap.ID: {Connection: ap.ConnectedAt, Radios: map[uint8]string{3: "accepted"}}}
	m.rrmJobs["native"] = job
	m.status[ap.ID+"/radio:3"] = ApplyStatus{State: "acknowledged", At: time.Now()}
	m.settled[ap.ID] = configurationKey(effectiveRadioConfig(active, ap), ap.ConnectedAt)
	generation := m.masterPolicyGenerations[ap.ID]
	m.mu.Unlock()
	m.tickRRM(time.Now())
	m.mu.Lock()
	state := m.rrmJobs["native"].State
	after := m.masterPolicyGenerations[ap.ID]
	m.mu.Unlock()
	if state != "completed" || after != generation {
		t.Fatal("source provenance caused false RRM timeout/restoration", state, after, generation)
	}
}

func TestRRMRFFastAPRejectionDoesNotCancelAnotherAPProducer(t *testing.T) {
	m, f, ap, cfg := rrmRFSubmissionFixture(t, 1)
	peerF, peer := newDeferredAP(t, m.engine)
	peer.Radios, peer.Capabilities, peer.GeneralCapabilities = ap.Radios, ap.Capabilities, ap.GeneralCapabilities
	for _, radio := range append([]RadioSetting(nil), cfg.Radios...) {
		radio.AP = peer.ID
		cfg.Radios = append(cfg.Radios, radio)
	}
	m.mu.Lock()
	m.config = cfg
	m.known[peer.ID] = peer
	job := m.rrmJobs["native"]
	job.Targets[peer.ID] = peer.ConnectedAt
	job.before = &cfg
	job.AppliedSignature = wirelessConfigKey(cfg)
	m.rrmJobs["native"] = job
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m.submitRRMRadioPlan(ctx, ap, effectiveRadioConfig(cfg, ap), cfg)
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-ctx.Done():
		t.Fatal("first AP not sent")
	}
	m.mu.Lock()
	flight := m.wlanPackets[ap.ID].Stream
	m.mu.Unlock()
	f.mu.Lock()
	f.dropACK = false
	f.onCommand = nil
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = first.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 1}}}
	_, _ = f.conn.Write(ack.Assemble())
	select {
	case <-flight.Done:
	case <-ctx.Done():
		t.Fatal("first AP did not drain")
	}
	m.tickRRM(time.Now())
	m.mu.Lock()
	pending := m.rrmJobs["native"].submissionFailed
	m.mu.Unlock()
	if !pending {
		t.Fatal("fast negative ACK discarded the other AP's producer")
	}
	if selected := m.submitRRMRadioPlan(ctx, peer, effectiveRadioConfig(cfg, peer), cfg); !selected[3] {
		t.Fatal("second AP's RF not queued")
	}
	m.mu.Lock()
	flight = m.wlanPackets[peer.ID].Stream
	pending = m.rrmJobs["native"].submissionFailed
	retained := m.rrmJobs["native"].before != nil
	m.mu.Unlock()
	if pending || retained {
		t.Fatal("finished producer retained its old full source config")
	}
	if flight != nil {
		select {
		case <-flight.Done:
		case <-ctx.Done():
			t.Fatal("second AP did not drain")
		}
	}
	barrier, err := m.engine.QueueAP(ctx, peer, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = barrier.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rrmRFOperations(peerF); !reflect.DeepEqual(got, [][2]uint8{{3, 2}, {3, 1}}) {
		t.Fatal("another AP's rejection changed RF submission", got)
	}
}
