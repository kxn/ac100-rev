package admin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestLEDPlanEditDoesNotReplayBaseAndDoesNotWaitForACK(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	on := true
	cfg.APDefaults.LED = &on
	m.mu.Lock()
	m.config = cfg
	o, _ := effectiveAPOptions(cfg, ap)
	s := m.ledStateLocked(ap, o)
	s.Status, s.Sent = 1, true
	m.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	now := time.Now().UTC()
	next := m.snapshot()
	next.Version++
	next.APDefaults.LEDTimer = &APLEDTimer{Enabled: true, Timezone: "UTC", Close: LEDTimerEndpoint{Day: 7, Hour: uint8((now.Hour() + 23) % 24), Minute: uint8(now.Minute()), Second: uint8(now.Second())}, Open: LEDTimerEndpoint{Day: 7, Hour: uint8((now.Hour() + 1) % 24), Minute: uint8(now.Minute()), Second: uint8(now.Second())}}
	if configurationDispatchKey(cfg) != configurationDispatchKey(next) {
		t.Fatal("LED plan edit revoked other producer generations")
	}
	before := len(sendTimingEvents(f))
	entered, _ := holdInterleaveACK(t, f)
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	status := m.ledStates[ap.ID].Status
	timer := m.ledStates[ap.ID].Timer
	m.mu.Unlock()
	if err != nil || status != 2 || timer == nil {
		t.Fatal("plan edit waited for LED ACK or lost timer", err, status, timer)
	}
	first := waitMasterRFPacket(t, entered)
	if err := m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
	if got := sendTimingEvents(f)[before:]; !reflect.DeepEqual(got, []uint16{0x39}) {
		t.Fatal("LED plan edit replayed base/RF/WLAN", got)
	}
}

func TestLEDBaseFailureKeepsOldDBProfileAndAcceptedBaseReleasesBeforeACK(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "queue_failed"}[fail], func(t *testing.T) {
			m, _, f, ap, cfg := sendTimingFixture(t)
			ap.GeneralCapabilities = append(ap.GeneralCapabilities, 1<<10)
			off, on := false, true
			cfg.APDefaults.LEDWiFiSync = &off
			if fail {
				raw, _ := json.Marshal(ap)
				ap = cweng.APStatus{}
				_ = json.Unmarshal(raw, &ap)
			}
			m.mu.Lock()
			m.config, m.known[ap.ID] = cfg, ap
			o, _ := effectiveAPOptions(cfg, ap)
			s := m.ledStateLocked(ap, o)
			s.Status, s.Sent = 2, true
			m.mu.Unlock()
			mac := [6]byte{2, 3, 4, 5, 6, 7}
			m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: ap.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: time.Now()})
			next := m.snapshot()
			next.Version++
			next.APDefaults.LEDWiFiSync = &on
			entered, _ := holdInterleaveACK(t, f)
			m.mu.Lock()
			err := m.persistConfigLocked(next, managementUser)
			state := m.status[ap.ID+"/ap-config-edit"]
			m.mu.Unlock()
			if err != nil || (state.State == "blocked") != fail {
				t.Fatal("base submission outcome differs", err, state, fail)
			}
			count, _ := m.clients.RadioCount(ap.ID, 1)
			m.mu.Lock()
			closed := m.ledWiFiClosedLocked(ap)
			pending := m.ledStates[ap.ID].Edit
			m.mu.Unlock()
			if fail {
				if count != 1 || closed || pending != nil {
					t.Fatal("failed base committed LED profile or emitted event6", count, closed, pending)
				}
				return
			}
			if count != 0 || !closed || pending != nil {
				t.Fatal("accepted base did not synchronously apply LED event/profile", count, closed, pending)
			}
			first := waitMasterRFPacket(t, entered)
			releaseRFResult(t, f, first, 1)
			checksumReceiptBarrier(t, m, ap)
			m.mu.Lock()
			closed = m.ledWiFiClosedLocked(ap)
			m.mu.Unlock()
			if !closed {
				t.Fatal("late base rejection undid native profile commit")
			}
		})
	}
}

func TestLEDDataCheckStandbyAndDisabledPlanExpiryRetainNativeTimer(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	now := ledClock([]int{0, 12, 0, 0})
	cfg.APDefaults.LEDTimer = &APLEDTimer{Enabled: true, Timezone: "UTC", Close: ledEndpoint([]int{7, 23, 0, 0}), Open: ledEndpoint([]int{7, 6, 0, 0})}
	m.mu.Lock()
	m.config = cfg
	o, _ := effectiveAPOptions(cfg, ap)
	s := m.ledStateLocked(ap, o)
	s.Status, s.Sent = 1, true
	m.armLEDPlanLocked(s, o, now)
	timer := s.Timer
	checking := ap
	checking.Online, checking.State = false, "DATE_CHECK"
	m.updateLEDLifecycleLocked(ap, checking)
	if s.Timer != timer || !s.Sent || s.Status != 1 || s.Run != 2 {
		m.mu.Unlock()
		t.Fatal("DATA_CHECK was treated as AP manager Leave", s)
	}
	standby := ap
	standby.MultiLinkSet, standby.MultiLink = true, 2
	m.updateLEDLifecycleLocked(checking, standby)
	m.known[ap.ID] = standby
	if s.Sent || s.Status != 1 || s.Timer != timer {
		m.mu.Unlock()
		t.Fatal("standby reset more than native sent bit", s)
	}
	before := m.config
	next := before
	next.APDefaults = cloneOptions(before.APDefaults)
	next.APDefaults.LEDTimer.Enabled = false
	m.config = next
	m.syncAPTraversalLocked(next, false)
	ds, ns := m.submitLEDConfigurationAtLocked(before, now)
	if s.Timer != timer {
		m.mu.Unlock()
		t.Fatal("standby config edit canceled native timer")
	}
	now = timer.Due
	more, notifications := m.fireLEDTimersLocked(now)
	ds = append(ds, more...)
	ns = append(ns, notifications...)
	if s.Configured != 0 || s.Status != 1 || s.Timer == nil || s.Timer.Operation != 1 {
		m.mu.Unlock()
		t.Fatal("standby expiry failed to update configured byte/rearm disabled raw plan", s)
	}
	m.mu.Unlock()
	finishLEDNotifications(m, ds, ns)
	checksumReceiptBarrier(t, m, ap)
	if len(privateValues(f, 0x39)) != 0 {
		t.Fatal("standby timer sent to AP")
	}
	m.mu.Lock()
	m.updateLEDLifecycleLocked(standby, ap)
	m.known[ap.ID] = ap
	m.mu.Unlock()
	m.observeLEDEchoAt(ap.ID, ap.ConnectedAt, 1, now)
	checksumReceiptBarrier(t, m, ap)
	values := privateValues(f, 0x39)
	if len(values) != 1 || binary.BigEndian.Uint32(values[0]) != 0 {
		t.Fatal("new master echo did not consume retained configured byte", values)
	}
	m.mu.Lock()
	reset := ap
	reset.Online, reset.State = false, "RESET"
	m.updateLEDLifecycleLocked(ap, reset)
	m.known[ap.ID] = reset
	ds, ns = m.fireLEDTimersLocked(now.Add(24 * time.Hour))
	timer = s.Timer
	m.mu.Unlock()
	finishLEDNotifications(m, ds, ns)
	if timer != nil {
		t.Fatal("offline entry resurrected LED timer")
	}
}

func TestLEDTimersWorkerDeliversIndependentOfReconcileAndStops(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	plan := &APLEDTimer{Enabled: true, Timezone: "UTC", Close: ledEndpoint([]int{7, 23, 0, 0}), Open: ledEndpoint([]int{7, 6, 0, 0})}
	cfg.APDefaults.LEDTimer = plan
	m.mu.Lock()
	m.config = cfg
	o, _ := effectiveAPOptions(cfg, ap)
	s := m.ledStateLocked(ap, o)
	s.Status, s.Sent = 1, true
	s.Timer = &apLEDTimerEvent{Due: time.Now().Add(20 * time.Millisecond), Operation: 2}
	m.mu.Unlock()
	sent := make(chan struct{}, 1)
	f.mu.Lock()
	f.onCommand = func(p *capwap.ParsedPacket) {
		for _, el := range p.Elements {
			if el.Type == 0x25 {
				if _, ok := privateEnvelopeValue(el.Value, 0x39); ok {
					select {
					case sent <- struct{}{}:
					default:
					}
				}
			}
		}
	}
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.runLEDTimers(ctx) }()
	select {
	case <-sent:
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("LED timer depended on main reconciliation poll")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("LED worker failed to stop")
	}
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	status, timer := s.Status, s.Timer
	m.mu.Unlock()
	if status != 2 || timer == nil || !timer.Due.After(time.Now()) {
		t.Fatal("native expiry did not rearm", status, timer)
	}
}

func TestVendorLEDTimerPreservesWeekdaysSecondsAndUnsetWord(t *testing.T) {
	columns := map[string]*string{}
	for k, v := range map[string]string{"led": "-1", "led_timer_enable": "1", "led_close_date": "mon", "led_close_time": "23:41:17", "led_open_date": "fri", "led_open_time": "06:12:53"} {
		value := v
		columns[k] = &value
	}
	o, err := vendorAPOptions(radioVendorRow(columns))
	if err != nil || o.LEDTimer == nil || !o.LEDTimer.Enabled || o.NativeLEDValue == nil || *o.NativeLEDValue != 0xffffffff || o.LEDTimer.Close.Day != 1 || o.LEDTimer.Close.Second != 17 || o.LEDTimer.Open.Day != 5 || o.LEDTimer.Open.Second != 53 {
		t.Fatal("native weekly endpoints/unset word lost", o, err)
	}
	copy := cloneOptions(o)
	copy.LEDTimer.Open.Second = 0
	*copy.NativeLEDValue = 0
	if o.LEDTimer.Open.Second != 53 || *o.NativeLEDValue != 0xffffffff {
		t.Fatal("LED profile borrowed source pointers")
	}
	// This old import was represented by a Monday overnight window;
	// native endpoints instead keep the LED off from Monday night until
	// the next Monday morning. Retain the source's cross-week semantics.
	plan := APLEDTimer{Enabled: true, Timezone: "UTC", Close: LEDTimerEndpoint{Day: 1, Hour: 23}, Open: LEDTimerEndpoint{Day: 1, Hour: 6}}
	on, op, _ := nativeLEDPlan(plan, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	if on || op != 1 {
		t.Fatal("weekly pair collapsed to a one-night window")
	}
}
