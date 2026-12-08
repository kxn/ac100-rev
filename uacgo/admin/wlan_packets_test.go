package admin

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestWLANPendingTransitionsMatchOriginalCallbacks(t *testing.T) {
	data, err := os.ReadFile("../../docs/wlan-packet-worker-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Waiting                  bool
			Before, Operation, After uint8
		} `json:"producer_rows"`
	}
	if err := json.Unmarshal(data, &evidence); err != nil || len(evidence.Rows) != 48 {
		t.Fatal("missing original producer execution", err)
	}
	for _, row := range evidence.Rows {
		m, _ := testController(t)
		ap := cweng.APStatus{ID: "a", ConnectedAt: time.Unix(1, 0)}
		m.mu.Lock()
		state := m.wlanPacketStateLocked(ap)
		state.Waiting = row.Waiting
		state.Slots[[2]uint8{1, 1}] = &wlanPacketSlot{Kind: row.Before}
		p := m.queueWLANIntentLocked(ap, "s", "new", 1, 1, row.Operation)
		got := p.Kind
		m.mu.Unlock()
		if got != row.After {
			t.Fatalf("%+v: got %#x", row, got)
		}
	}
}

func waitWLANFlight(t *testing.T, m *Manager, ap cweng.APStatus) {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		m.mu.Lock()
		state := m.wlanPackets[ap.ID]
		ready := state != nil && state.Slots[[2]uint8{1, 1}] != nil && state.Slots[[2]uint8{1, 1}].Flight != nil
		m.mu.Unlock()
		if ready {
			return
		}
		select {
		case <-deadline:
			t.Fatal("WLAN producer not queued")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestWLANDeferredBuildUsesLatestDBOrCancelsUnconstructedADD(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(map[bool]string{false: "replace", true: "delete"}[remove], func(t *testing.T) {
			m, e, f, ap, cfg := sendTimingFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			entered, release := holdInterleaveACK(t, f)
			blocker, err := e.QueueAP(ctx, ap, 7, nil)
			if err != nil {
				t.Fatal(err)
			}
			var blocked *capwap.ParsedPacket
			select {
			case blocked = <-entered:
			case <-ctx.Done():
				t.Fatal("FIFO blocker not sent")
			}
			done := make(chan error, 1)
			go func() { done <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
			waitWLANFlight(t, m, ap)
			next := cfg
			next.Services = append([]Service(nil), cfg.Services...)
			next.Services[0].SSID = "Latest"
			if remove {
				next.Services[0].Deleting = true
				next.Services[0].Enabled = false
			}
			m.mu.Lock()
			err = m.persistConfigLocked(next, managementAPEvent)
			if err != nil {
				m.mu.Unlock()
				t.Fatal(err)
			}
			m.mu.Unlock()
			f.mu.Lock()
			f.dropACK = false
			f.mu.Unlock()
			release(blocked)
			if _, err := blocker.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("deferred producer did not finish")
			}
			var methods []uint16
			f.mu.Lock()
			for _, packet := range f.packets {
				for _, el := range packet.Elements {
					if el.Type == 0x400 || el.Type == 0x403 {
						methods = append(methods, el.Type)
						if el.Type == 0x400 && string(el.Value[19:]) != "Latest" {
							t.Errorf("constructed stale SSID %q", el.Value[19:])
						}
					}
				}
			}
			f.mu.Unlock()
			if remove && len(methods) != 0 || !remove && (len(methods) != 1 || methods[0] != 0x400) {
				t.Fatal("unconstructed ADD merge differs", methods)
			}
		})
	}
}

func TestWLANConstructedADDThenEditUsesDeleteAdd(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release := holdInterleaveACK(t, f)
	done := make(chan error, 1)
	go func() { done <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("ADD not sent")
	}
	next := cfg
	next.Services = append([]Service(nil), cfg.Services...)
	next.Services[0].SSID = "Latest"
	m.mu.Lock()
	if err := m.persistConfigLocked(next, managementAPEvent); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	m.mu.Unlock()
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
		t.Fatal("ADD not completed")
	}
	if err := m.apply(ctx, ap, next.Services[0], next); err != nil {
		t.Fatal(err)
	}
	events := sendTimingEvents(f)
	var methods []uint16
	for _, el := range events {
		if el == 0x400 || el == 0x403 {
			methods = append(methods, el)
		}
	}
	if len(methods) != 3 || methods[0] != 0x400 || methods[1] != 0x403 || methods[2] != 0x400 {
		t.Fatal("pending modification lost native delete/add", methods)
	}
}

func TestWLANLateACKFollowsOperationButCannotSatisfyNewMaster(t *testing.T) {
	for _, scenario := range []string{"late-ack", "new-master", "new-config"} {
		t.Run(scenario, func(t *testing.T) {
			m, e, f, ap, cfg := sendTimingFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered, release := holdInterleaveACK(t, f)
			done := make(chan error, 1)
			go func() { done <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
			var packet *capwap.ParsedPacket
			select {
			case packet = <-entered:
			case <-time.After(time.Second):
				t.Fatal("ADD not sent")
			}
			m.mu.Lock()
			flight := m.wlanPackets[ap.ID].Stream
			m.mu.Unlock()
			cancel()
			if err := <-done; err == nil {
				t.Fatal("observer cancellation ignored")
			}
			if scenario == "new-master" {
				m.resyncConfiguration(ap)
			}
			if scenario == "new-config" {
				next := cfg
				next.Services = append([]Service(nil), cfg.Services...)
				next.Services[0].SSID = "AfterTimeout"
				m.mu.Lock()
				err := m.persistConfigLocked(next, managementAPEvent)
				m.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				cfg = next
			}
			f.mu.Lock()
			f.dropACK = false
			f.mu.Unlock()
			release(packet)
			wait, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			if _, err := e.Request(wait, ap.ID, 7, nil); err != nil {
				t.Fatal(err)
			}
			// Native type3 continuations yield to queued control packets;
			// a later ordinary request is not a whole-worker completion fence.
			select {
			case <-flight.Done:
			case <-wait.Done():
				t.Fatal("accepted WLAN stream did not finish")
			}
			m.mu.Lock()
			version := m.applied[ap.ID+"/"+cfg.Services[0].ID]
			m.mu.Unlock()
			if scenario == "new-master" && version != "" || scenario != "new-master" && version != serviceVersion(cfg.Services[0], ap, cfg) {
				t.Fatal("operation completion lost or consumed newer master", version)
			}
		})
	}
}

func TestWLANMatchingMasterSeedsConstructedStateWithoutADD(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	if _, err := m.allocate(ap.ID, cfg.Services[0].ID, 1, 1); err != nil {
		t.Fatal(err)
	}
	m.initializeConfigurationMaster(ap, false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	for _, kind := range sendTimingEvents(f) {
		if kind == 0x400 || kind == 0x403 {
			t.Fatal("matching master replayed WLAN", kind)
		}
	}
	m.mu.Lock()
	state := m.wlanPackets[ap.ID].Slots[[2]uint8{1, 1}]
	kind := state.Kind
	m.mu.Unlock()
	if kind != 0x10 {
		t.Fatal("matching master missed type initialization", kind)
	}
}

func TestWLANMoveDeleteCompletionCannotAcknowledgeUnsentDestination(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.Capabilities[0].MaxSSID = 4
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	next := m.snapshot()
	next.Services = append([]Service(nil), next.Services...)
	next.Services[0].APBindings = []ServiceAPBinding{{AP: ap.ID, Radios: []ServiceRadioBinding{{Radio: 1, WLAN: 3, VLAN: 1}}}}
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementAPEvent)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.deleteUnboundWLANs(ctx, ap); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	early := m.applied[ap.ID+"/"+next.Services[0].ID] == serviceVersion(next.Services[0], ap, effectiveRadioConfig(next, ap))
	m.mu.Unlock()
	if early {
		t.Fatal("old-slot DELETE acknowledged the unsent new-slot ADD")
	}
	m.reconcileAP(ctx, ap, m.snapshot())
	f.mu.Lock()
	defer f.mu.Unlock()
	add := false
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if el.Type == 0x400 && len(el.Value) >= 2 && el.Value[0] == 1 && el.Value[1] == 3 {
				add = true
			}
		}
	}
	if !add {
		t.Fatal("copied-slot move never emitted destination ADD")
	}
}

func TestWLANDeferredOldDeleteCannotDeleteReplacementOwner(t *testing.T) {
	m, e, f, ap, _ := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.mu.Lock()
	m.owned[ap.ID] = map[uint8]map[uint8]bool{1: {1: true}}
	m.mu.Unlock()
	entered, release := holdInterleaveACK(t, f)
	blocker, err := e.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("FIFO blocker not sent")
	}
	done := make(chan error, 1)
	go func() { done <- m.deleteUnboundWLANs(ctx, ap) }()
	waitWLANFlight(t, m, ap)
	if _, err := m.allocate(ap.ID, "replacement", 1, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.stageWLAN(ap.ID, "replacement", 1, 1, true); err != nil {
		t.Fatal(err)
	}
	m.dirtyAP(ap.ID)
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	if _, err := blocker.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("old deletion did not notice newer revision")
		}
	case <-ctx.Done():
		t.Fatal("old deletion did not finish")
	}
	for _, kind := range sendTimingEvents(f) {
		if kind == 0x403 {
			t.Fatal("stale deferred deletion reached replacement")
		}
	}
	if m.assigned(ap.ID, "replacement", 1) != 1 || !m.ownsAny(ap.ID, 1) {
		t.Fatal("replacement ownership lost")
	}
}
