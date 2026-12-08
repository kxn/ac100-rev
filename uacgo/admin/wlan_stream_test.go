package admin

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func wlanStreamFixture(t *testing.T) (*Manager, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.Capabilities = []cweng.RadioCapability{{RadioID: 1, MaxSSID: 3, Band: "2.4 GHz", Channels: []int{1, 6, 11}}, {RadioID: 2, MaxSSID: 3, Band: "5 GHz", Channels: []int{36, 40}}}
	cfg := Config{}
	for i, key := range [][2]uint8{{2, 3}, {1, 2}, {2, 1}} {
		service := Service{ID: []string{"first", "earlier", "middle"}[i], SSID: "NativeWiFi", Security: "open", Enabled: true, Radios: RadioList{key[0]}, APBindings: []ServiceAPBinding{{AP: ap.ID, Radios: []ServiceRadioBinding{{Radio: key[0], WLAN: key[1], VLAN: 200}}}}}
		cfg.Services = append(cfg.Services, service)
	}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.config = cfg
	m.mu.Unlock()
	return m, f, ap, cfg
}

func wlanStreamOperations(f *deferredAP) [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][2]string
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if el.Type == 0x400 || el.Type == 0x403 {
				out = append(out, [2]string{hex.EncodeToString([]byte{byte(el.Type >> 8), byte(el.Type)}), hex.EncodeToString(el.Value[:2])})
			}
		}
	}
	return out
}

func TestWLANAPStreamCursorAndRewindMatchOriginalWorker(t *testing.T) {
	data, err := os.ReadFile("../../docs/wlan-add-worker-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Edit       bool `json:"edit_earlier"`
			Operations [][]any
		} `json:"cursor_rows"`
	}
	if err := json.Unmarshal(data, &evidence); err != nil || len(evidence.Rows) != 2 {
		t.Fatal("missing native cursor executions", err)
	}
	for _, row := range evidence.Rows {
		t.Run(map[bool]string{false: "radio-slot-order", true: "rewind-earlier"}[row.Edit], func(t *testing.T) {
			m, f, ap, cfg := wlanStreamFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ctx = m.prepareWLANBatch(ctx, ap, cfg)
			entered, release := holdInterleaveACK(t, f)
			done := make(chan error, 1)
			go func() { done <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
			var packet *capwap.ParsedPacket
			select {
			case packet = <-entered:
			case <-ctx.Done():
				t.Fatal("WLAN stream did not start")
			}
			if row.Edit {
				next := cfg
				next.Services = append([]Service(nil), cfg.Services...)
				next.Services[1].SSID = "Changed"
				m.mu.Lock()
				err := m.persistConfigLocked(next, managementAPEvent)
				m.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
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
				t.Fatal("WLAN stream stalled")
			}
			var want [][2]string
			for _, op := range row.Operations {
				typ := uint16(op[0].(float64))
				want = append(want, [2]string{hex.EncodeToString([]byte{byte(typ >> 8), byte(typ)}), op[1].(string)})
			}
			if got := wlanStreamOperations(f); !reflect.DeepEqual(got, want) {
				t.Fatal("native cursor order differs", got, want)
			}
			m.mu.Lock()
			stream := m.wlanPackets[ap.ID].Stream
			waiting := m.wlanPackets[ap.ID].Waiting
			m.mu.Unlock()
			if stream != nil || waiting {
				t.Fatal("drained stream kept a worker/waiting flag")
			}
		})
	}
}

func TestWLANAPStreamRetainsEarlierACKWhenLaterSlotIsRejected(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(packet *capwap.ParsedPacket) {
		f.mu.Lock()
		f.dropACK = true
		f.mu.Unlock()
		code := uint32(0)
		for _, el := range packet.Elements {
			if el.Type == 0x400 && el.Value[0] == 2 && el.Value[1] == 1 {
				code = 1
			}
		}
		ack, _ := capwap.NewParsedPacket(packet.Control.MsgType + 1)
		ack.Control.SeqNum = packet.Control.SeqNum
		value := make([]byte, 4)
		binary.BigEndian.PutUint32(value, code)
		ack.Elements = []capwap.Element{{Type: 0x21, Value: value}}
		_, _ = f.conn.Write(ack.Assemble())
	}
	f.mu.Unlock()
	if err := m.apply(ctx, ap, cfg.Services[0], cfg); !cweng.IsCommandRejection(err) {
		t.Fatal("late slot rejection lost", err)
	}
	m.mu.Lock()
	state := m.wlanPackets[ap.ID]
	first := state.Slots[[2]uint8{1, 2}]
	rejected := state.Slots[[2]uint8{2, 1}]
	later := state.Slots[[2]uint8{2, 3}]
	firstComplete := first.Completed == first.Version && m.applied[ap.ID+"/earlier"] != ""
	rejectedComplete := rejected.Completed == rejected.Version && rejected.Failed != rejected.Version && rejected.Rejection != "" && m.status[ap.ID+"/middle"].State == "rejected"
	laterComplete := later.Kind&15 == 0 && later.Completed == later.Version && m.status[ap.ID+"/first"].State == "acknowledged"
	drained := state.Stream == nil
	for _, service := range cfg.Services {
		key := ap.ID + "/" + service.ID
		status := m.status[key]
		status.At = time.Now().Add(-time.Minute)
		m.status[key] = status
	}
	m.mu.Unlock()
	if !firstComplete {
		t.Fatal("later failure undid earlier acknowledged slot")
	}
	if !rejectedComplete {
		t.Fatal("rejected slot lost its native completion or diagnostic")
	}
	if !laterComplete || len(wlanStreamOperations(f)) != 3 {
		t.Fatal("negative response aborted later slots")
	}
	if !drained {
		t.Fatal("failed stream retained its worker")
	}
	if plans := m.prepareWLANBatch(ctx, ap, cfg).Value(wlanBatchPlansKey{}).(map[string]wlanServicePlan); len(plans) != 0 {
		t.Fatal("negative response manufactured a 30-second WLAN retry", plans)
	}
}

func TestWLANAPStreamDrainsAfterObserverCancellationAcrossAllSlots(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	entered, release := holdInterleaveACK(t, f)
	done := make(chan error, 1)
	go func() { done <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("WLAN stream not sent")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("observer cancellation ignored")
		}
	case <-time.After(time.Second):
		t.Fatal("observer did not return")
	}
	m.mu.Lock()
	flight := m.wlanPackets[ap.ID].Stream
	m.mu.Unlock()
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	select {
	case <-flight.Done:
		if flight.Error != nil {
			t.Fatal(flight.Error)
		}
	case <-time.After(time.Second):
		t.Fatal("accepted stream did not drain")
	}
	if len(wlanStreamOperations(f)) != 3 {
		t.Fatal("later slots were cancelled with observer")
	}
}

func TestWLANAPStreamNativeChecksumDrainsBeforeUnrelatedRuntimeFailure(t *testing.T) {
	m, f, ap, cfg, expected := nativeDeletionChecksumFixture(t)
	ctx := context.Background()
	m.mu.Lock()
	m.status[ap.ID+"/roaming"] = ApplyStatus{State: "failed"}
	m.mu.Unlock()
	if err := m.deleteUnboundWLANs(ctx, ap); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	queued := timer != nil && timer.Pending != nil
	generation := m.masterPolicyGenerations[ap.ID]
	m.mu.Unlock()
	if !queued {
		t.Fatal("WLAN empty callback waited for later roaming/commit")
	}
	// Later runtime bookkeeping advances the revision while the native saved
	// timer remains valid. Its real ACK can settle metadata without resending.
	if !m.dirtyMasterPolicy(ap, generation, "runtime-test", "new") {
		t.Fatal("runtime callback superseded")
	}
	m.commitAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	if got := checksumWireValues(f); len(got) != 1 || got[0] != expected {
		t.Fatal("runtime failure blocked or rewrote native WLAN timer", got)
	}
	m.mu.Lock()
	delete(m.status, ap.ID+"/roaming")
	m.mu.Unlock()
	m.commitAP(ctx, ap, cfg)
	if got := checksumWireValues(f); len(got) != 1 {
		t.Fatal("metadata-only completion resent an acknowledged native digest", got)
	}
	m.mu.Lock()
	ack := m.status[ap.ID+"/configuration-commit"].State
	m.mu.Unlock()
	if ack != "acknowledged" {
		t.Fatal("latest metadata was not settled", ack)
	}
}

func TestWLANMatchingMasterDoesNotReplayDisabledConfiguredBindings(t *testing.T) {
	for _, cap63 := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "capability63"}[cap63], func(t *testing.T) {
			m, _, f, ap, cfg := sendTimingFixture(t)
			if cap63 {
				ap.GeneralCapabilities = append(ap.GeneralCapabilities, 1<<31)
			}
			cfg.Services[0].Enabled = false
			cfg.Services[0].APBindings = []ServiceAPBinding{{AP: ap.ID, Radios: []ServiceRadioBinding{{Radio: 1, WLAN: 1, VLAN: 1}}}}
			m.mu.Lock()
			m.config = cfg
			m.known[ap.ID] = ap
			m.mu.Unlock()
			if !cap63 {
				if _, err := m.allocate(ap.ID, cfg.Services[0].ID, 1, 1); err != nil {
					t.Fatal(err)
				}
				if err := m.stageWLAN(ap.ID, cfg.Services[0].ID, 1, 1, true); err != nil {
					t.Fatal(err)
				}
			}
			m.initializeConfigurationMaster(ap, false)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			m.reconcileAP(ctx, ap, cfg)
			if got := wlanStreamOperations(f); len(got) != 0 {
				t.Fatal("matching disabled service manufactured WLAN work", got)
			}
			if cap63 {
				m.mu.Lock()
				p := m.wlanPackets[ap.ID].Slots[[2]uint8{1, 1}]
				kind := p.Kind
				m.mu.Unlock()
				if kind != 0 || m.assigned(ap.ID, cfg.Services[0].ID, 1) != 1 {
					t.Fatal("type_init invented ADD or lost disabled logical binding", kind)
				}
			}
		})
	}
}

func TestWLANAPStreamContinuationKeepsPositionAheadOfLaterControl(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	entered, release := holdInterleaveACK(t, f)
	done := make(chan error, 1)
	go func() { done <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("WLAN stream did not start")
	}
	probe, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	if _, err := probe.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("continuation did not drain")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	first, control, last := -1, -1, -1
	for i, p := range f.packets {
		if p.Control.MsgType == 7 && len(p.Elements) == 0 {
			control = i
		}
		for _, el := range p.Elements {
			if el.Type == 0x400 {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
	}
	if first < 0 || last <= first || control <= last {
		t.Fatal("later control overtook the native continuation", first, last, control)
	}
}

func TestChecksumTimerLateACKCompletesAfterObserverStops(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	armTestChecksum(t, m, ap, Config{Version: 1}, time.Unix(100, 0))
	entered, release := holdInterleaveACK(t, f)
	deliveries := m.fireChecksumTimers(context.Background(), time.Unix(110, 0))
	if len(deliveries) != 1 {
		t.Fatal("timer did not submit a marker")
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-time.After(time.Second):
		t.Fatal("marker not sent")
	}
	observer, cancel := context.WithCancel(context.Background())
	cancel()
	m.finishChecksumDelivery(observer, deliveries[0])
	m.mu.Lock()
	early := m.status[ap.ID+"/configuration-commit"].State
	m.mu.Unlock()
	if early == "acknowledged" || early == "failed" {
		t.Fatal("observer deadline invented transport completion", early)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(packet)
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if _, err := deliveries[0].ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	status := m.status[ap.ID+"/configuration-commit"].State
	ack := deliveries[0].commit.Acknowledged
	m.mu.Unlock()
	if status != "acknowledged" || !ack {
		t.Fatal("real late ACK lost after observer returned", status, ack)
	}
}

func TestWLANAPStreamNegativeACKStillSendsRateMLOAndDrainSwitches(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ap.GeneralCapabilities = []uint32{1 << 13, 1 << 11}
	ap.SubCapabilities = map[uint16]uint32{0x5f: 2}
	for i := range cfg.Services {
		cfg.Services[i].Security = "wpa2-psk"
		cfg.Services[i].Passphrase = "native-password"
	}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.config = cfg
	m.mu.Unlock()
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) {
		f.mu.Lock()
		f.dropACK = true
		f.mu.Unlock()
		code := byte(0)
		for _, el := range p.Elements {
			if el.Type == 0x400 || el.Type == 0x25 && binary.BigEndian.Uint16(el.Value[6:8]) == 0x45 {
				code = 1
			}
		}
		ack, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
		ack.Control.SeqNum = p.Control.SeqNum
		ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, code}}}
		_, _ = f.conn.Write(ack.Assemble())
	}
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	if err := m.apply(ctx, ap, cfg.Services[0], cfg); !cweng.IsCommandRejection(err) {
		t.Fatal("missing actual rejection", err)
	}
	// The drain callback submits IGMP packets independently. A trailing FIFO
	// barrier observes those packets without turning their ACKs into WLAN gates.
	barrier, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = barrier.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	var core, rate, mlo int
	lastWLAN, drain := -1, -1
	for i, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x400 {
				core++
				lastWLAN = i
			}
			if el.Type == 0x25 {
				switch binary.BigEndian.Uint16(el.Value[6:8]) {
				case 0x45:
					rate++
					lastWLAN = i
				case 0xc0:
					mlo++
					lastWLAN = i
				case 0x71, 0x73:
					drain = i
				}
			}
		}
	}
	f.mu.Unlock()
	if core != 3 || rate != 3 || mlo != 3 || drain <= lastWLAN {
		t.Fatal("negative response truncated dependencies or tail", core, rate, mlo, lastWLAN, drain)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, service := range cfg.Services {
		if m.status[ap.ID+"/"+service.ID].State != "rejected" {
			t.Fatal("AP rejection was hidden", service.ID)
		}
	}
}
