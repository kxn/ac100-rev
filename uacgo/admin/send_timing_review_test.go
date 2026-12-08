package admin

import (
	"context"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func sendTimingFixture(t *testing.T) (*Manager, *cweng.Engine, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25} // Multi-link AP uses the checksum transport.
	ap.Capabilities = []cweng.RadioCapability{{RadioID: 1, MaxSSID: 1, Channels: []int{1, 6, 11}}}
	p := defaultMobility()
	p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
	channel := 6
	cfg := Config{Mobility: &p, Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &channel}}, Services: []Service{{ID: "office", SSID: "Office", Security: "open", Enabled: true, Radios: []uint8{1}}}}
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	return m, e, f, ap, cfg
}

func sendTimingEvents(f *deferredAP) []uint16 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var result []uint16
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type != 0x25 {
				result = append(result, el.Type)
			}
			if el.Type == 0x25 && len(el.Value) >= 10 {
				result = append(result, capwap.Uint16BE(el.Value[6:8]))
			}
		}
	}
	return result
}

func TestSendTimingWLANAndStatisticsPrecedeRoamingOnMaster(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	expireChecksumTimers(t, m)
	events := sendTimingEvents(f)
	find := func(typ uint16, after int) int {
		for i := after + 1; i < len(events); i++ {
			if events[i] == typ {
				return i
			}
		}
		t.Fatalf("missing ordered packet %x after %d: %x", typ, after, events)
		return -1
	}
	wlan := find(0x400, -1)
	reporting := find(0x55, wlan)
	channels := find(0x66, reporting)
	roaming := find(0x57, channels)
	find(0x41, roaming)
	before := len(events)
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	expireChecksumTimers(t, m)
	if got := sendTimingEvents(f); len(got) != before {
		t.Fatal("unchanged poll repeated master initialization", events, got)
	}
}

func TestSendTimingMatchingChecksumReplaysRuntimeWithoutRFOrWLAN(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	radio, wlan := m.applied[ap.ID+"/radio:1"], m.applied[ap.ID+"/office"]
	m.mu.Unlock()
	start := len(sendTimingEvents(f))
	m.masterTimeSyncNeeded(ap) // the same checksum does not call resyncConfiguration
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	events := sendTimingEvents(f)[start:]
	var control []uint16
	for _, typ := range events {
		if typ == 0x41 {
			t.Fatal("matching-checksum runtime replay manufactured another configuration marker", events)
		}
		if typ == 0x400 || typ == 0x403 || typ == 8 || typ == 0x1f || typ == 0x404 || typ == 0x406 || typ == 0x411 || typ == 0x416 {
			t.Fatal("matching checksum resent RF/WLAN", events)
		}
		if typ == 0x55 || typ == 0x66 || typ == 0x57 {
			control = append(control, typ)
		}
	}
	if !reflect.DeepEqual(control, []uint16{0x55, 0x66, 0x57}) {
		t.Fatal("unchanged master missed unconditional callback or reordered it", control, events)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if radio == "" || wlan == "" || m.applied[ap.ID+"/radio:1"] != radio || m.applied[ap.ID+"/office"] != wlan {
		t.Fatal("runtime replay invalidated persistent configuration")
	}
}

func TestSendTimingLateReportingACKCannotConsumeNewMasterEvent(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered := make(chan *capwap.ParsedPacket, 1)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) { entered <- p }
	f.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); m.applyReporting(ctx, ap, cfg) }()
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-ctx.Done():
		t.Fatal("reporting never entered FIFO")
	}
	m.masterTimeSyncNeeded(ap)
	f.mu.Lock()
	f.onCommand = nil
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = first.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	if _, err := f.conn.Write(ack.Assemble()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old reporting ACK never completed")
	}
	m.mu.Lock()
	stale := m.applied[ap.ID+"/reporting"]
	m.mu.Unlock()
	if stale != "" {
		t.Fatal("old ACK consumed new master's replay")
	}
	m.applyReporting(ctx, ap, cfg)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x55 {
			count++
		}
	}
	if count != 2 {
		t.Fatal("new master did not receive fresh55", count)
	}
}

func TestSendTimingObsoleteBatchCannotPublishRuntimeOrCommit(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ctx, _, current := m.masterPolicyContext(context.Background(), ap)
	if !current {
		t.Fatal("initial batch rejected")
	}
	m.masterTimeSyncNeeded(ap)
	m.applyReporting(ctx, ap, cfg)
	m.applyMobility(ctx, ap, cfg)
	m.applyMasterTimeSync(ctx, ap)
	m.commitAP(ctx, ap, cfg)
	c, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := e.Request(c, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	if got := sendTimingEvents(f); len(got) != 0 {
		t.Fatal("superseded batch emitted runtime/marker", got)
	}
}

func TestSendTimingManagementFailureDoesNotSuppressOtherMasterCallbacks(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 5, 1 // LED39 belongs to Echo/action, not base.
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	counts := map[uint16]int{}
	for _, typ := range sendTimingEvents(f) {
		counts[typ]++
	}
	if counts[0x55] != 1 || counts[0x57] != 1 || counts[0x41] != 0 {
		t.Fatal("failed management truncated unrelated callbacks or committed a failed batch", counts)
	}
}

func TestSendTimingRepeatedMasterAndPollCyclesKeepRuntimeOrder(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A background66 may precede configuration. The explicit roam callback
	// must still send its own66 after55 on every new master event.
	m.syncWorkingChannels(ctx)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	start := len(sendTimingEvents(f))
	for cycle := 0; cycle < 128; cycle++ {
		m.masterTimeSyncNeeded(ap)
		for poll := 0; poll < 2; poll++ {
			m.applyBalance(ctx, ap, cfg)
			m.applyReporting(ctx, ap, cfg)
			m.applyMobility(ctx, ap, cfg)
		}
		if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
			t.Fatal(cycle, err)
		}
	}
	var controls []uint16
	for _, typ := range sendTimingEvents(f)[start:] {
		if typ == 0x55 || typ == 0x66 || typ == 0x57 {
			controls = append(controls, typ)
		}
	}
	if len(controls) != 128*3 {
		t.Fatal("poll duplicated or master lost control packets", len(controls))
	}
	for i := 0; i < len(controls); i += 3 {
		if !reflect.DeepEqual(controls[i:i+3], []uint16{0x55, 0x66, 0x57}) {
			t.Fatal("runtime control ordering drifted", i, controls[i:i+3])
		}
	}
}

func TestSendTimingCapability51MatchingReportsDoNotCreateCommitLoop(t *testing.T) {
	m, e := testController(t)
	e.RegisterObservationHandlers()
	f, ap := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		var elements []capwap.Element
		for _, el := range p.Elements {
			if el.Type != 0x32 {
				elements = append(elements, el)
			}
		}
		p.Elements = append(elements, capwap.Element{Type: 0x32, Value: []byte{3, 0, 8, 0, 0, 8, 0, 0}})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	report := func(seq byte, checksum []byte) {
		t.Helper()
		p, _ := capwap.NewParsedPacket(9)
		p.Control.SeqNum = seq
		p.Elements = []capwap.Element{privateSetting(0x41, checksum)}
		if _, err := f.conn.Write(p.Assemble()); err != nil {
			t.Fatal(err)
		}
		select {
		case rsp := <-f.responses:
			if rsp.Control.MsgType != 10 {
				t.Fatal("unexpected master response", rsp.Control.MsgType)
			}
		case <-ctx.Done():
			t.Fatal("master report timed out")
		}
	}
	report(5, make([]byte, 16))
	ap = e.APs()[0]
	ap.Radios = 1
	ap.Capabilities = []cweng.RadioCapability{{RadioID: 1, MaxSSID: 1, Channels: []int{1, 6, 11}}}
	p := defaultMobility()
	p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
	cfg := Config{Mobility: &p, Services: []Service{{ID: "office", SSID: "Office", Security: "open", Enabled: true, Radios: []uint8{1}}}}
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	expireChecksumTimers(t, m)
	var checksum []byte
	f.mu.Lock()
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if el.Type == 0x25 {
				if b, ok := privateEnvelopeValue(el.Value, 0x41); ok {
					checksum = append([]byte(nil), b...)
				}
			}
		}
	}
	f.mu.Unlock()
	if len(checksum) != 16 {
		t.Fatal("initial deferred batch had no marker")
	}
	for i := 0; i < 16; i++ {
		report(byte(i+6), checksum)
		fresh := e.APs()[0]
		fresh.Radios, fresh.Capabilities = ap.Radios, ap.Capabilities
		m.mu.Lock()
		m.known[ap.ID] = fresh
		m.mu.Unlock()
		m.reconcileAP(ctx, fresh, cfg)
		checksumReceiptBarrier(t, m, fresh)
		expireChecksumTimers(t, m)
	}
	counts := map[uint16]int{}
	for _, typ := range sendTimingEvents(f) {
		counts[typ]++
	}
	if counts[0x41] != 1 || counts[0x55] != 17 || counts[0x57] != 17 {
		t.Fatal("matching capability51 reports either lost replay or generated checksum feedback", counts)
	}
}

func TestSendTimingMasterWakeDuringPendingACKReplaysWithoutPollingDelay(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e, func(p *capwap.ParsedPacket) {
		var elements []capwap.Element
		for _, el := range p.Elements {
			if el.Type != 0x32 {
				elements = append(elements, el)
			}
		}
		p.Elements = append(elements, capwap.Element{Type: 0x32, Value: []byte{3, 0, 8, 0}})
	})
	p := defaultMobility()
	p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
	m.mu.Lock()
	m.config = Config{Mobility: &p}
	m.mu.Unlock()
	barrier, cancelBarrier := context.WithTimeout(context.Background(), time.Second)
	defer cancelBarrier()
	m.syncWorkingChannels(barrier)
	if _, err := e.Request(barrier, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	entered := make(chan *capwap.ParsedPacket, 1)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) { entered <- p }
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { defer close(finished); m.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("manager did not stop")
		}
	}()
	m.masterTimeSyncNeeded(ap)
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-time.After(time.Second):
		t.Fatal("worker never reached pending ACK")
	}
	m.masterTimeSyncNeeded(ap)
	until := time.Now().Add(200 * time.Millisecond)
	for len(m.configurationWake) > 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if len(m.configurationWake) > 0 {
		t.Fatal("manager did not consume wake while old worker was running")
	}
	replayed := make(chan struct{}, 1)
	f.mu.Lock()
	f.onCommand = func(p *capwap.ParsedPacket) {
		for _, el := range p.Elements {
			if el.Type == 0x25 {
				if _, ok := privateEnvelopeValue(el.Value, 0x55); ok {
					select {
					case replayed <- struct{}{}:
					default:
					}
				}
			}
		}
	}
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = first.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
	if _, err := f.conn.Write(ack.Assemble()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-replayed:
	case <-time.After(700 * time.Millisecond):
		t.Fatal("master replay waited for the2s polling timer after old ACK")
	}
}

func TestSendTimingDefenseStagesFollowRDWLANAndStatistics(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities[0] |= 1<<15 | 1<<16
	cfg.Protection = &ProtectionConfig{}
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	events := sendTimingEvents(f)
	var phase []uint16
	for _, typ := range events {
		if typ == 0x404 || typ == 0x48 || typ == 0x400 || typ == 0x55 || typ == 0x47 || typ == 0x57 {
			phase = append(phase, typ)
		}
	}
	if !reflect.DeepEqual(phase, []uint16{0x404, 0x48, 0x400, 0x55, 0x47, 0x57}) {
		t.Fatal("ARP90 or DHCP10 ran in the wrong master phase", events)
	}
}
