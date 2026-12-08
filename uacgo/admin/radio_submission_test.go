package admin

import (
	"context"
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func waitRadioSubmission(t *testing.T, m *Manager, ap cweng.APStatus, radio uint8) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		f := m.radioFlights[radioSlot{ap.ID, radio}]
		done := f != nil && f.Pending == 0
		m.mu.Unlock()
		if done {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("RF physical receipt did not complete", ap.ID, radio)
}

func ordinaryRFFixture(t *testing.T) (*Manager, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, f, ap, cfg := checksumReceiptFixture(t)
	ap.Capabilities = []cweng.RadioCapability{nativeInitialRadioCapability(1, false, false, false, 0), nativeInitialRadioCapability(2, true, false, false, 0)}
	cfg.Radios = nil
	for _, c := range ap.Capabilities {
		cfg.Radios = append(cfg.Radios, newNativeRadio(ap, c, true))
	}
	m.mu.Lock()
	m.config, m.known[ap.ID] = cfg, ap
	m.mu.Unlock()
	return m, f, ap, cfg
}

func releaseRFResult(t *testing.T, f *deferredAP, p *capwap.ParsedPacket, code byte) {
	t.Helper()
	f.mu.Lock()
	f.dropACK = false
	f.onCommand = nil
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
	ack.Control.SeqNum = p.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, code}}}
	if _, err := f.conn.Write(ack.Assemble()); err != nil {
		t.Fatal(err)
	}
}

func TestOrdinaryRFQueuesAllRadiosAndCallbacksBeforeACK(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	entered, _ := holdInterleaveACK(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, r := range cfg.Radios {
			m.reconcileRadio(ctx, ap, r, cfg)
		}
	}()
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-ctx.Done():
		t.Fatal("RF never sent")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("next RF producer waited for previous ACK")
	}
	m.mu.Lock()
	for _, r := range cfg.Radios {
		flight := m.radioFlights[radioSlot{ap.ID, r.Radio}]
		if flight == nil || flight.Pending != 2 {
			m.mu.Unlock()
			t.Fatal("OFF and ON not accepted before ACK", r.Radio)
		}
	}
	state := m.wlanPackets[ap.ID]
	callbacks := state != nil && state.Waiting && state.LastSend
	m.applied[ap.ID+"/rates"] = "newer-rates"
	m.mu.Unlock()
	if !callbacks {
		t.Fatal("native WLAN callbacks deferred until ACK")
	}
	// Observation cancellation cannot revoke already accepted producers.
	cancel()
	releaseRFResult(t, f, first, 0)
	for _, r := range cfg.Radios {
		waitRadioSubmission(t, m, ap, r.Radio)
	}
	m.mu.Lock()
	rates := m.applied[ap.ID+"/rates"]
	m.mu.Unlock()
	if rates != "newer-rates" {
		t.Fatal("late RF completion invalidated newer rate state")
	}
	if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 2}, {1, 1}, {2, 2}, {2, 1}}) {
		t.Fatal("unexpected RF queue order", got)
	}
}

func TestOrdinaryRFNegativeResultsNeverRecoverOrRepeatConsumedProducer(t *testing.T) {
	for _, rejected := range []string{"off", "on"} {
		t.Run(rejected, func(t *testing.T) {
			m, f, ap, cfg := ordinaryRFFixture(t)
			entered, _ := holdInterleaveACK(t, f)
			if rejected == "on" {
				f.mu.Lock()
				f.rejectPrivate, f.rejectCount = 8, 1
				f.mu.Unlock()
			}
			m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
			var first *capwap.ParsedPacket
			select {
			case first = <-entered:
			case <-time.After(time.Second):
				t.Fatal("OFF not sent")
			}
			code := byte(0)
			if rejected == "off" {
				code = 1
			}
			releaseRFResult(t, f, first, code)
			waitRadioSubmission(t, m, ap, 1)
			m.mu.Lock()
			key := ap.ID + "/radio:1"
			status := m.status[key]
			status.At = status.At.Add(-time.Hour)
			m.status[key] = status
			m.mu.Unlock()
			if status.State != "rejected" {
				t.Fatal("OFF/ON errors not combined", status)
			}
			for i := 0; i < 3; i++ {
				m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
			}
			checksumReceiptBarrier(t, m, ap)
			if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 2}, {1, 1}}) {
				t.Fatal("negative response invented RF recovery/retry", rejected, got)
			}
		})
	}
}

func TestOrdinaryRFQueueFailureDoesNotCreateTimerOrRetry(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	entered, _ := holdInterleaveACK(t, f)
	ctx := context.Background()
	if _, err := m.engine.QueueAP(ctx, ap, 7, nil); err != nil {
		t.Fatal(err)
	}
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-time.After(time.Second):
		t.Fatal("blocker not sent")
	}
	m.engine.SetResourceLimits(m.engine.MaxAPSessions(), 1)
	tail, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.reconcileRadio(ctx, ap, cfg.Radios[0], cfg)
	m.mu.Lock()
	status := m.status[ap.ID+"/radio:1"]
	request := m.hasChecksumRequestLocked(ap)
	m.mu.Unlock()
	if status.State != "blocked" || request {
		t.Fatal("failed OFF submission generated callback/timer", status, request)
	}
	releaseRFResult(t, f, first, 0)
	wait, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if _, err := tail.Wait(wait); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	m.reconcileRadio(ctx, ap, cfg.Radios[0], cfg)
	checksumReceiptBarrier(t, m, ap)
	if got := rrmRFOperations(f); len(got) != 0 {
		t.Fatal("queue failure manufactured a later DB retry", got)
	}
}

func TestOrdinaryRFLateACKCannotCompleteReplacementWithIdenticalBytes(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	entered, _ := holdInterleaveACK(t, f)
	m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-time.After(time.Second):
		t.Fatal("RF not sent")
	}
	m.mu.Lock()
	old := m.radioFlights[radioSlot{ap.ID, 1}]
	delete(m.applied, ap.ID+"/radio:1")
	delete(m.radioFlights, radioSlot{ap.ID, 1})
	m.mu.Unlock()
	m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
	m.mu.Lock()
	replacement := m.radioFlights[radioSlot{ap.ID, 1}]
	m.mu.Unlock()
	m.finishRadioSubmission(1, old, nil)
	m.mu.Lock()
	pending := replacement.Pending
	m.mu.Unlock()
	if old == replacement || pending != 2 {
		t.Fatal("old ACK consumed an identical newer producer")
	}
	releaseRFResult(t, f, first, 0)
	waitRadioSubmission(t, m, ap, 1)
	if got := rrmRFOperations(f); len(got) != 4 {
		t.Fatal("fresh native producer was lost", got)
	}
}

func TestModelReconnectAddsNewRadioWithoutResettingLegacyHistory(t *testing.T) {
	m, _ := testController(t)
	old := cweng.APStatus{ID: "02:00:00:00:00:92", MAC: "02:00:00:00:00:92", EntryID: 1, ModelID: 111, Radios: 2, Capabilities: []cweng.RadioCapability{nativeInitialRadioCapability(1, false, false, false, 0), nativeInitialRadioCapability(2, true, false, false, 0)}}
	cfg := m.config
	cfg.APProfiles = []APProfile{{AP: old.ID, Name: "Keep"}}
	for _, c := range old.Capabilities {
		cfg.Radios = append(cfg.Radios, newNativeRadio(old, c, true))
	}
	m.mu.Lock()
	m.config, m.known[old.ID] = cfg, old
	m.mu.Unlock()
	ap := old
	ap.ModelID = 222
	ap.Radios = 3
	ap.Capabilities = append([]cweng.RadioCapability(nil), old.Capabilities...)
	third := old.Capabilities[1]
	third.RadioID = 3
	ap.Capabilities = append(ap.Capabilities, third)
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if len(m.config.Radios) != 3 {
		t.Fatal("connect after model-reset did not allocate added RF", m.config.Radios)
	}
	for _, r := range m.config.Radios {
		if r.Radio == 3 {
			if _, err := nativeRFChecksumRadio(r, ap, third); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Existing source-less profiles are retained, not retroactively zeroed.
	missing := cfg
	missing.Radios = append([]RadioSetting(nil), cfg.Radios...)
	missing.Radios[0].NativeRF = nil
	if !m.initializeAdditionalNativeRadiosLocked(&missing, old, ap) || missing.Radios[0].NativeRF != nil {
		t.Fatal("new-radio allocation invented existing history")
	}
}

func TestModelReconnectAddedRadioUsesFullParentBandOrdinal(t *testing.T) {
	m, _ := testController(t)
	parent := cweng.APStatus{ID: "parent", Capabilities: []cweng.RadioCapability{nativeInitialRadioCapability(1, false, false, false, 0), nativeInitialRadioCapability(2, true, false, false, 0)}}
	third := parent.Capabilities[1]
	third.RadioID = 3
	parent.Capabilities = append(parent.Capabilities, third)
	old := parent
	old.ID = "child"
	old.Capabilities = parent.Capabilities[:2]
	old.Radios = 2
	ap := frequencyRoleAP(4, old, parent.ID)
	ap.Capabilities = parent.Capabilities
	ap.Radios = 3
	cfg := Config{}
	for _, c := range parent.Capabilities {
		cfg.Radios = append(cfg.Radios, newNativeRadio(parent, c, c.RadioID != 3))
	}
	m.known[parent.ID] = parent
	if !m.initializeAdditionalNativeRadiosLocked(&cfg, old, ap) {
		t.Fatal("new RF not allocated")
	}
	found := false
	for _, r := range cfg.Radios {
		if r.AP == ap.ID && r.Radio == 3 {
			found = true
			if r.Enabled == nil || *r.Enabled {
				t.Fatal("new second5G inherited first5G enable")
			}
		}
	}
	if !found {
		t.Fatal("missing new RF")
	}
}

func TestObsoleteModelRadioDoesNotSendOrBlockCommit(t *testing.T) {
	m, f, ap, cfg := checksumReceiptFixture(t)
	stale := RadioSetting{AP: ap.ID, Radio: 3}
	cfg.Radios = append(cfg.Radios, stale)
	sum, err := m.nativeConfigurationChecksum(ap, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ap.MultiLinkChecksum = hex.EncodeToString(sum[:])
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.status[ap.ID+"/radio:3"] = ApplyStatus{State: "failed"}
	m.mu.Unlock()
	m.reconcileRadio(context.Background(), ap, stale, cfg)
	m.commitAP(context.Background(), ap, cfg)
	m.mu.Lock()
	status := m.status[ap.ID+"/configuration-commit"]
	m.mu.Unlock()
	if status.State != "verified" || len(rrmRFOperations(f)) != 0 {
		t.Fatal(fmt.Sprint("obsolete radio blocked current model: ", status))
	}
}

func TestOrdinaryRFSessionCleanupDropsPendingOwnerWithoutErasingNewSeed(t *testing.T) {
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprint(seeded), func(t *testing.T) {
			m, f, ap, cfg := ordinaryRFFixture(t)
			entered, _ := holdInterleaveACK(t, f)
			m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
			var first *capwap.ParsedPacket
			select {
			case first = <-entered:
			case <-time.After(time.Second):
				t.Fatal("RF not sent")
			}
			key := ap.ID + "/radio:1"
			m.mu.Lock()
			if seeded {
				newer := ap
				newer.ConnectedAt = newer.ConnectedAt.Add(time.Second)
				m.known[ap.ID] = newer
				m.applied[key] = configurationKey("new-master-seed", newer.ConnectedAt)
				m.status[key] = ApplyStatus{State: "verified"}
			}
			m.clearAPSessionLocked(ap.ID, ap.ConnectedAt)
			flight := m.radioFlights[radioSlot{ap.ID, 1}]
			status, exists := m.status[key]
			m.mu.Unlock()
			if flight != nil || exists != seeded || seeded && status.State != "verified" {
				t.Fatal("session cleanup retained pending owner or erased replacement state", flight, status, exists)
			}
			releaseRFResult(t, f, first, 0)
			checksumReceiptBarrier(t, m, ap)
			m.mu.Lock()
			status, exists = m.status[key]
			m.mu.Unlock()
			if exists != seeded || seeded && status.State != "verified" {
				t.Fatal("old ACK restored retired session status", status, exists)
			}
		})
	}
}

func TestOrdinaryRFLegacyCommitWaitsForActualReceipts(t *testing.T) {
	for _, negative := range []bool{false, true} {
		t.Run(fmt.Sprint(negative), func(t *testing.T) {
			m, f, ap, cfg := ordinaryRFFixture(t)
			ap.GeneralCapabilities = nil
			m.mu.Lock()
			m.known[ap.ID] = ap
			m.mu.Unlock()
			entered, _ := holdInterleaveACK(t, f)
			m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
			var first *capwap.ParsedPacket
			select {
			case first = <-entered:
			case <-time.After(time.Second):
				t.Fatal("RF not sent")
			}
			m.commitAP(context.Background(), ap, cfg)
			m.mu.Lock()
			state := m.status[ap.ID+"/configuration-commit"].State
			settled := m.settled[ap.ID]
			m.mu.Unlock()
			if state != "queued" || settled != "" {
				t.Fatal("legacy commit invented RF ACK", state, settled)
			}
			code := byte(0)
			if negative {
				code = 1
			}
			releaseRFResult(t, f, first, code)
			waitRadioSubmission(t, m, ap, 1)
			m.commitAP(context.Background(), ap, cfg)
			m.mu.Lock()
			state = m.status[ap.ID+"/configuration-commit"].State
			settled = m.settled[ap.ID]
			m.mu.Unlock()
			want := "acknowledged"
			if negative {
				want = "rejected"
			}
			if state != want || (settled != "") == negative {
				t.Fatal("legacy commit ignored actual RF outcome", state, settled)
			}
		})
	}
}

func TestRRMLegacyCommitWaitsForAcceptedSubmission(t *testing.T) {
	m, f, ap, cfg := rrmRFSubmissionFixture(t, 1)
	if ap.SupportsConfigurationChecksum() {
		t.Fatal("fixture needs a legacy AP")
	}
	entered, _ := holdInterleaveACK(t, f)
	m.submitRRMRadioPlan(context.Background(), ap, cfg, cfg)
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-time.After(time.Second):
		t.Fatal("RRM RF not sent")
	}
	m.commitAP(context.Background(), ap, cfg)
	m.mu.Lock()
	state := m.status[ap.ID+"/configuration-commit"].State
	m.mu.Unlock()
	if state != "queued" {
		t.Fatal("legacy RRM commit invented RF ACK", state)
	}
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	m.commitAP(context.Background(), ap, cfg)
	m.mu.Lock()
	state = m.status[ap.ID+"/configuration-commit"].State
	settled := m.settled[ap.ID]
	m.mu.Unlock()
	if state != "rejected" || settled != "" {
		t.Fatal("legacy RRM commit ignored native rejection", state, settled)
	}
}
