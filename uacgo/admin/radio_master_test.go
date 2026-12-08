package admin

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestRadioOperationStatesMatchOriginalSenderAndMaster(t *testing.T) {
	b, err := os.ReadFile("../../docs/radio-master-operation-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Enabled, Operation, Reinit int
		Recipient                  bool
		SendError                  bool `json:"send_error"`
		Changed                    bool
		After                      []int
		Trace                      [][]json.RawMessage
	}
	var e struct{ States, Masters, Joins []row }
	if err = json.Unmarshal(b, &e); err != nil || len(e.States) != 64 || len(e.Masters) != 32 || len(e.Joins) != 4 {
		t.Fatal("missing original RF lifecycle evidence", err)
	}
	for _, r := range e.States {
		op := radioOperation{Operation: uint8(r.Operation), Reinit: r.Reinit != 0}
		if r.Recipient {
			code := op.prepare(r.Enabled != 0)
			if (code == 1 || code == 2) && !r.SendError {
				op.accepted(code)
			}
		}
		if int(op.Operation) != r.After[2] || op.Reinit != (r.After[0] != 0) {
			t.Fatal("Go RF state differs from original sender", r, op)
		}
	}
	for _, r := range e.Masters {
		op := radioOperation{Operation: uint8(r.Operation), Reinit: r.Reinit != 0}
		if r.Changed {
			code := op.prepare(r.Enabled != 0)
			if code == 1 || code == 2 {
				op.accepted(code)
			}
		} else {
			op.matching(r.Enabled != 0)
		}
		if int(op.Operation) != r.After[2] || op.Reinit != (r.After[0] != 0) {
			t.Fatal("master state differs from original", r, op)
		}
	}
	for _, r := range e.Joins {
		m := &Manager{}
		ap := cweng.APStatus{ID: "native", EntryID: 1, ConnectedAt: time.Unix(100, 0), Capabilities: []cweng.RadioCapability{{RadioID: 1}}}
		p := m.radioOperationLocked(ap, 1, r.Enabled != 0)
		p.Reinit = r.Reinit != 0
		p.Operation = 2
		enabled := r.Enabled != 0
		m.initializeRadioOperationsForJoinLocked(Config{Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Enabled: &enabled}}}, ap)
		if int(p.Operation) != r.After[2] || p.Reinit != (r.After[0] != 0) {
			t.Fatal("Join cleared reinit history or retained wrong op", r, p)
		}
	}
}

func waitMasterRFPacket(t *testing.T, entered <-chan *capwap.ParsedPacket) *capwap.ParsedPacket {
	t.Helper()
	select {
	case packet := <-entered:
		return packet
	case <-time.After(time.Second):
		t.Fatal("master RF packet not sent")
		return nil
	}
}

func prepareTestRadioMaster(m *Manager, ap cweng.APStatus, changed bool) {
	m.initializeConfigurationMaster(ap, changed)
	m.masterTimeSyncNeeded(ap)
}

func TestChangedMasterSubmitsOneRFWithoutJCSCallbacksOrDuplicateRate(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	ap.Capabilities = ap.Capabilities[:1]
	cfg.Radios = cfg.Radios[:1]
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.clients.APState(ap.ID, ap.ConnectedAt, true, time.Now(), true)
	m.clients.StationEvent(cweng.ClientEvent{MAC: [6]byte{2, 1, 2, 3, 4, 5}, APID: ap.ID, Connection: ap.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: time.Now()})
	prepareTestRadioMaster(m, ap, true)
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	m.submitMasterRadios(context.Background(), ap, cfg)
	firstPacket := waitMasterRFPacket(t, entered)
	m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
	m.observeRateDatabase(context.Background(), ap)
	m.mu.Lock()
	state := m.wlanPackets[ap.ID]
	callback := state.LastSend || state.Waiting || m.hasChecksumRequestLocked(ap)
	dirty := m.batchRevision[ap.ID] != revision
	m.mu.Unlock()
	if callback || dirty {
		t.Fatal("master RF borrowed JCS callback/checksum path", callback, dirty)
	}
	if count, _ := m.clients.RadioCount(ap.ID, 1); count != 1 {
		t.Fatal("master RF synthesized station release", count)
	}
	releaseRFResult(t, f, firstPacket, 0)
	waitRadioSubmission(t, m, ap, 1)
	checksumReceiptBarrier(t, m, ap)
	if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 1}}) {
		t.Fatal("master manufactured OFF or duplicate ON", got)
	}
	ratePackets := 0
	for _, kind := range sendTimingEvents(f) {
		if kind == 0x0a {
			ratePackets++
		}
	}
	if ratePackets != 1 {
		t.Fatal("master duplicated embedded rate producer", ratePackets)
	}
}

func TestRepeatedChangedMasterDoesNotTurnSettledOperationIntoReinit(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	prepareTestRadioMaster(m, ap, true)
	m.submitMasterRadios(context.Background(), ap, cfg)
	for _, r := range cfg.Radios {
		waitRadioSubmission(t, m, ap, r.Radio)
	}
	for i := 0; i < 3; i++ {
		prepareTestRadioMaster(m, ap, true)
		m.resyncConfiguration(ap)
		m.submitMasterRadios(context.Background(), ap, cfg)
		for _, r := range cfg.Radios {
			m.reconcileRadio(context.Background(), ap, r, cfg)
		}
	}
	checksumReceiptBarrier(t, m, ap)
	if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 1}, {2, 1}}) {
		t.Fatal("settled opcode manufactured reinit during master replay", got)
	}
	m.mu.Lock()
	state := m.status[ap.ID+"/radio:1"].State
	m.mu.Unlock()
	if state != "blocked" {
		t.Fatal("original invalid operation was hidden", state)
	}
}

func TestMatchingMasterInitializesRFIndependentlyOfPendingWLAN(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	m.mu.Lock()
	state := m.wlanPacketStateLocked(ap)
	slot := &wlanPacketSlot{Kind: 0x11, Intent: true}
	state.Slots[[2]uint8{1, 1}] = slot
	m.mu.Unlock()
	prepareTestRadioMaster(m, ap, false)
	m.submitMasterRadios(context.Background(), ap, cfg)
	for _, r := range cfg.Radios {
		m.reconcileRadio(context.Background(), ap, r, cfg)
	}
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	op := m.radioOperations[radioSlot{ap.ID, 1}].Operation
	same := m.wlanPackets[ap.ID].Slots[[2]uint8{1, 1}] == slot
	m.mu.Unlock()
	if op != 4 || !same || len(rrmRFOperations(f)) != 0 {
		t.Fatal("matching RF depended on WLAN drain or sent packets", op, same)
	}
}

func TestMasterRFResyncRemapsReceiptWithoutResendingAcceptedEvent(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	prepareTestRadioMaster(m, ap, true)
	entered, _ := holdInterleaveACK(t, f)
	m.submitMasterRadios(context.Background(), ap, cfg)
	first := waitMasterRFPacket(t, entered)
	m.resyncConfiguration(ap)
	m.submitMasterRadios(context.Background(), ap, cfg)
	for _, r := range cfg.Radios {
		m.reconcileRadio(context.Background(), ap, r, cfg)
	}
	releaseRFResult(t, f, first, 0)
	for _, r := range cfg.Radios {
		waitRadioSubmission(t, m, ap, r.Radio)
	}
	if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 1}, {2, 1}}) {
		t.Fatal("post-master resync duplicated accepted RF", got)
	}
	m.mu.Lock()
	status := m.status[ap.ID+"/radio:1"].State
	m.mu.Unlock()
	if status != "acknowledged" {
		t.Fatal("resync lost real master RF completion", status)
	}
}

func TestMasterSnapshotPrecedesLaterEditAndReversion(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	ap.Capabilities = ap.Capabilities[:1]
	cfg.Radios = cfg.Radios[:1]
	m.mu.Lock()
	m.config, m.known[ap.ID] = cfg, ap
	m.mu.Unlock()
	prepareTestRadioMaster(m, ap, true)
	next := cfg
	next.Radios = append([]RadioSetting(nil), cfg.Radios...)
	next.Radios[0] = cloneRadio(next.Radios[0])
	channel := 6
	next.Radios[0].Channel = &channel
	setNativeRFChannel(&next.Radios[0], channel)
	m.mu.Lock()
	m.config = next
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	m.submitMasterRadios(context.Background(), ap, next)
	first := waitMasterRFPacket(t, entered)
	m.reconcileRadio(context.Background(), ap, next.Radios[0], next)
	// Return to the original bytes while both prior producers are accepted.
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
	releaseRFResult(t, f, first, 0)
	waitRadioSubmission(t, m, ap, 1)
	checksumReceiptBarrier(t, m, ap)
	if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 1}, {1, 2}, {1, 1}, {1, 2}, {1, 1}}) {
		t.Fatal("edit/reversion was collapsed into old master receipt", got)
	}
	channels := []byte{}
	f.mu.Lock()
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if el.Type == 0x404 {
				channels = append(channels, el.Value[2])
			}
		}
	}
	f.mu.Unlock()
	if !reflect.DeepEqual(channels, []byte{0, 6, 0}) {
		t.Fatal("later edit overwrote callback snapshot", channels)
	}
}

func TestMasterRFReceiptCannotOverwriteRRMWithIdenticalVersion(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	prepareTestRadioMaster(m, ap, true)
	entered, _ := holdInterleaveACK(t, f)
	m.submitMasterRadios(context.Background(), ap, cfg)
	first := waitMasterRFPacket(t, entered)
	m.mu.Lock()
	old := m.radioFlights[radioSlot{ap.ID, 1}]
	m.rrmJobs["master-test"] = RRMJob{ID: "master-test", Rule: rrmRFRule(), State: "applying", Targets: map[string]time.Time{ap.ID: ap.ConnectedAt}, AppliedSignature: wirelessConfigKey(cfg)}
	m.mu.Unlock()
	m.submitRRMRadioPlan(context.Background(), ap, cfg, cfg)
	m.finishRadioSubmission(1, old, nil)
	m.mu.Lock()
	status := m.status[ap.ID+"/radio:1"].State
	m.mu.Unlock()
	if status != "applying" {
		t.Fatal("old master ACK completed the RRM event", status)
	}
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
}

func TestMasterRFTargetRoleGateDoesNotTouchSkippedOperations(t *testing.T) {
	for _, role := range []uint8{0, 5, 7} {
		t.Run(string(rune('0'+role)), func(t *testing.T) {
			m, f, ap, cfg := ordinaryRFFixture(t)
			ap = frequencyRoleAP(role, ap, "parent")
			m.mu.Lock()
			m.known[ap.ID] = ap
			m.mu.Unlock()
			prepareTestRadioMaster(m, ap, true)
			m.submitMasterRadios(context.Background(), ap, cfg)
			checksumReceiptBarrier(t, m, ap)
			expected := 2
			if role == 5 || role == 7 {
				expected = 0
			}
			if got := rrmRFOperations(f); len(got) != expected {
				t.Fatal("master sender selected excluded role", role, got)
			}
		})
	}
}
