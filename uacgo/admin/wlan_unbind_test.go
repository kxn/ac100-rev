package admin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestWLANLogicalUnbindAndDisableMatchOriginalDB(t *testing.T) {
	b, err := os.ReadFile("../../docs/wlan-unbind-order-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Slot             int
			Online           bool
			Unbound, Rebound string
			ACKs             int        `json:"delivered_acks"`
			Callbacks        [][]string `json:"unbind_callbacks"`
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 12 {
		t.Fatal("missing native DB ordering vectors", err)
	}
	for _, row := range evidence.Rows {
		if row.ACKs != 0 || row.Unbound[:2] != "00" || row.Rebound[:2] != "01" || len(row.Callbacks) != map[bool]int{false: 0, true: 1}[row.Online] {
			t.Fatal(row)
		}
		m, _ := testController(t)
		ap := cweng.APStatus{ID: "a", Radios: 1, Online: row.Online}
		s := Service{ID: "old", SSID: "Old", Security: "open", Radios: RadioList{1}}
		m.assignments = WLANAssignments{ap.ID: {s.ID: {1: uint8(row.Slot)}}}
		m.owned[ap.ID] = map[uint8]map[uint8]bool{uint8(row.Slot): {1: true}}
		m.mu.Lock()
		err = m.prepareWLANUnbindsLocked(ap, Config{Services: []Service{s}})
		m.mu.Unlock()
		if err != nil || m.assigned(ap.ID, s.ID, 1) != uint8(row.Slot) {
			t.Fatal("disable lost the logical DB binding", err)
		}
		s.Deleting = true
		m.mu.Lock()
		err = m.prepareWLANUnbindsLocked(ap, Config{Services: []Service{s}})
		m.mu.Unlock()
		if err != nil || m.assigned(ap.ID, s.ID, 1) != 0 || !m.ownsAny(ap.ID, uint8(row.Slot)) {
			t.Fatal("unbind waited for ACK or lost AP cache intent", err)
		}
		if slot, err := m.allocateRequested(ap.ID, "new", 1, 16, uint8(row.Slot)); err != nil || slot != uint8(row.Slot) {
			t.Fatal("freed native DB slot not reusable", slot, err)
		}
	}
}

func TestWLANReplacementStagesBeforeOneMarkerRegardlessOfServiceOrder(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	old := Service{ID: "old", SSID: "Old", Security: "open", Enabled: true, Radios: RadioList{1}}
	cfg := Config{Version: 1, Services: []Service{old}}
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	f.mu.Lock()
	before := len(f.packets)
	f.holdCache = true
	f.mu.Unlock()
	old.Enabled, old.Deleting = false, true
	next := Service{ID: "new", SSID: "New", Security: "open", Enabled: true, Radios: RadioList{1}}
	cfg = Config{Version: 2, Services: []Service{next, old}} // Creation comes first in config order.
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	if m.assigned(ap.ID, old.ID, 1) != 0 || m.assigned(ap.ID, next.ID, 1) != 1 {
		t.Fatal("single-slot replacement split into two batches", m.assignments)
	}
	f.mu.Lock()
	var methods []uint16
	for _, p := range f.packets[before:] {
		for _, el := range p.Elements {
			if el.Type == 0x403 || el.Type == 0x400 {
				methods = append(methods, el.Type)
			}
		}
	}
	oldStillActive := f.active[[2]byte{1, 1}] == "Old"
	f.mu.Unlock()
	if len(methods) != 2 || methods[0] != 0x403 || methods[1] != 0x400 || !oldStillActive {
		t.Fatal("delete/add sequence or deferred AP boundary differs", methods, oldStillActive)
	}
	expireChecksumTimers(t, m)
	f.mu.Lock()
	f.effectCacheLocked()
	active := f.active[[2]byte{1, 1}]
	f.mu.Unlock()
	if active != "New" || !m.ownsAny(ap.ID, 1) {
		t.Fatal("old deletion settlement destroyed replacement", active)
	}
}

func TestWLANRepeatedMovesBeforeMarkerRetireAllOldSlots(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	for i := range ap.Capabilities {
		ap.Capabilities[i].MaxSSID = 4
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s := Service{ID: "s", SSID: "Office", Security: "open", Enabled: true, Radios: RadioList{1}}
	cfg := Config{Version: 1, Services: []Service{s}}
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	for _, slot := range []uint8{3, 4} {
		s.APBindings = []ServiceAPBinding{{ap.ID, []ServiceRadioBinding{{1, slot, 20}}}}
		cfg = Config{Version: cfg.Version + 1, Services: []Service{s}}
		m.config = cfg
		m.reconcileAP(ctx, ap, cfg)
		if m.assigned(ap.ID, s.ID, 1) != slot {
			t.Fatal("move required marker of preceding move", slot, m.assignments)
		}
	}
	if !m.ownsAny(ap.ID, 1) || !m.ownsAny(ap.ID, 3) || !m.ownsAny(ap.ID, 4) {
		t.Fatal("uncommitted wire intent was lost")
	}
	expireChecksumTimers(t, m)
	if m.ownsAny(ap.ID, 1) || m.ownsAny(ap.ID, 3) || !m.ownsAny(ap.ID, 4) {
		t.Fatal("marker retired the wrong slot")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.active) != 1 || f.active[[2]byte{1, 4}] != "Office" {
		t.Fatal("AP retained an intermediate binding", f.active)
	}
}

func TestWLANLateDeleteACKCannotRetireReusedSlot(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	m.owned[ap.ID] = map[uint8]map[uint8]bool{1: {1: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release := holdInterleaveACK(t, f)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() { defer close(finished); done <- m.deleteUnboundWLANs(ctx, ap) }()
	defer func() { cancel(); <-finished }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("delete not queued")
	}
	if slot, err := m.allocate(ap.ID, "replacement", 1, 1); err != nil || slot != 1 {
		t.Fatal(slot, err)
	}
	m.dirtyAP(ap.ID)
	if err := m.stageWLAN(ap.ID, "replacement", 1, 1, true); err != nil {
		t.Fatal(err)
	}
	release(packet)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("old delete ACK accepted after new revision")
		}
	case <-ctx.Done():
		t.Fatal("delete did not return")
	}
	m.mu.Lock()
	receipt := m.pendingDeletes[ap.ID][1][1]
	m.mu.Unlock()
	if receipt || !m.ownsAny(ap.ID, 1) || m.assigned(ap.ID, "replacement", 1) != 1 {
		t.Fatal("late delete ACK touched new owner")
	}
}

func TestWLANUnbindWriteFailureKeepsDurableCleanupRecoverable(t *testing.T) {
	m, _ := testController(t)
	ap := cweng.APStatus{ID: "a", Radios: 1}
	m.assignments = WLANAssignments{ap.ID: {"old": {1: 1}}}
	m.owned[ap.ID] = map[uint8]map[uint8]bool{1: {1: true}}
	path := m.path
	block := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(block, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	m.path = filepath.Join(block, "controller.json")
	m.mu.Lock()
	err := m.prepareWLANUnbindsLocked(ap, Config{})
	m.mu.Unlock()
	if err == nil || m.assigned(ap.ID, "old", 1) != 1 || !m.ownsAny(ap.ID, 1) {
		t.Fatal("failed write lost logical/wire state", err)
	}
	m.path = path
	m.mu.Lock()
	err = m.prepareWLANUnbindsLocked(ap, Config{})
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(path), "wlan-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state wlanState
	if err := json.Unmarshal(b, &state); err != nil || len(state.Assignments) != 0 || !state.Owned[ap.ID][1][1] {
		t.Fatal("logical release lost durable anonymous cleanup", err)
	}
}

func TestWLANConfigPublicationUnbindsOfflineWithoutDiscardingUnknownFrequency(t *testing.T) {
	m, _ := testController(t)
	mask := uint16(257)
	ap := cweng.APStatus{ID: "offline", InventoryOnly: true}
	s := Service{ID: "s", SSID: "Office", Security: "open", Enabled: true, Radios: RadioList{1}, AutoBindFrequencies: &mask}
	m.known[ap.ID] = ap
	m.config.Services = []Service{s}
	m.assignments = WLANAssignments{ap.ID: {s.ID: {1: 1}}}
	m.owned[ap.ID] = map[uint8]map[uint8]bool{1: {1: true}}
	next := m.config
	next.Version++
	s.Enabled = false
	next.Services = []Service{s}
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	m.mu.Unlock()
	if err != nil || m.assigned(ap.ID, s.ID, 1) != 1 {
		t.Fatal("disable or incomplete model destroyed the offline DB binding", err)
	}
	next = m.config
	next.Version++
	s.Deleting = true
	next.Services = []Service{s}
	m.mu.Lock()
	err = m.persistConfigLocked(next, managementUser)
	m.mu.Unlock()
	if err != nil || m.assigned(ap.ID, s.ID, 1) != 0 || !m.ownsAny(ap.ID, 1) {
		t.Fatal("configuration publication waited for an offline recipient", err)
	}
	m.finishDeletions()
	if len(m.config.Services) != 0 || !m.ownsAny(ap.ID, 1) {
		t.Fatal("service removal discarded offline cache cleanup")
	}
}

func TestWLANWriteAheadOwnershipSurvivesSupersededAddACK(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	s := Service{ID: "s", SSID: "Office", Security: "open", Enabled: true, Radios: RadioList{1}}
	cfg := m.config
	cfg.Services = []Service{s}
	m.config = cfg
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release := holdInterleaveACK(t, f)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() { defer close(finished); done <- m.apply(ctx, ap, s, cfg) }()
	defer func() { cancel(); <-finished }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("ADD not queued")
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.path), "wlan-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state wlanState
	if err := json.Unmarshal(b, &state); err != nil || !state.Owned[ap.ID][1][1] {
		t.Fatal("unacknowledged ADD had no durable cache ownership", err)
	}
	next := m.config
	next.Version++
	s.Enabled, s.Deleting = false, true
	next.Services = []Service{s}
	m.mu.Lock()
	err = m.persistConfigLocked(next, managementUser)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	release(packet)
	select {
	case <-done: // Its remaining callbacks may be superseded or already complete.
	case <-ctx.Done():
		t.Fatal("old ADD did not finish")
	}
	if m.assigned(ap.ID, s.ID, 1) != 0 || !m.ownsAny(ap.ID, 1) {
		t.Fatal("old ADD ACK resurrected its binding or lost cleanup")
	}
}
