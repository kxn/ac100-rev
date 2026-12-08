package admin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/mobility"
)

type ledOracleRow struct {
	Kind               string
	Input              map[string]json.RawMessage
	Changes            map[string]json.RawMessage
	BaseChanged        bool `json:"base_changed"`
	BaseFailed         bool `json:"base_failed"`
	Operation          uint8
	Clock, Close, Open []int
	Current            uint32
	Output             struct {
		Configured      uint32
		Status          uint8
		Sent            uint32
		Sync, Scheduled bool
		Packets         []uint32
		Timers          []struct {
			Seconds   int
			Operation uint8
		}
	}
}

func ledOracleRows(t *testing.T) []ledOracleRow {
	t.Helper()
	b, err := os.ReadFile("../../docs/native-led-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct{ Rows []ledOracleRow }
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 47 {
		t.Fatal("missing original LED branch evidence", err)
	}
	return evidence.Rows
}

func ledInput[T any](input map[string]json.RawMessage, key string, fallback T) T {
	if b := input[key]; len(b) > 0 {
		_ = json.Unmarshal(b, &fallback)
	}
	return fallback
}

func ledClock(clock []int) time.Time {
	return time.Date(2026, 12, 6+clock[0], clock[1], clock[2], clock[3], 0, time.UTC)
}
func ledEndpoint(values []int) LEDTimerEndpoint {
	return LEDTimerEndpoint{Day: uint8(values[0]), Hour: uint8(values[1]), Minute: uint8(values[2]), Second: uint8(values[3])}
}

func ledOracleFixture(t *testing.T, row ledOracleRow) (*Manager, *deferredAP, cweng.APStatus, APOptions, time.Time) {
	t.Helper()
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap = frequencyRoleAP(ledInput(row.Input, "role", uint8(0)), ap, "parent")
	ap.MultiLinkSet, ap.MultiLink = true, 1
	if !ledInput(row.Input, "master", true) {
		ap.MultiLink = 2
	}
	state := ledInput(row.Input, "state", uint8(2))
	if state == 0 {
		ap.Online, ap.State = false, "OFFLINE"
	}
	if state == 1 {
		ap.Online, ap.State = false, "CONFIGURE"
	}
	ap.GeneralCapabilities = append([]uint32(nil), ap.GeneralCapabilities...)
	for len(ap.GeneralCapabilities) < 2 {
		ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0)
	}
	o := APOptions{}
	value := ledInput(row.Input, "configured", uint32(1))
	o.NativeLEDValue = &value
	if ledInput(row.Input, "sync", false) {
		on := true
		o.LEDWiFiSync = &on
		ap.GeneralCapabilities[1] |= 1 << 10
	}
	if ledInput(row.Input, "support_sync", false) {
		ap.GeneralCapabilities[1] |= 1 << 10
	}
	close := ledInput(row.Input, "close", []int{7, 23, 0, 0})
	open := ledInput(row.Input, "open_", []int{7, 6, 0, 0})
	if ledInput(row.Input, "scheduled", false) || row.Kind == "expiry" || row.Kind == "clock_change" || row.Kind == "standby" || row.Kind == "offline" {
		o.LEDTimer = &APLEDTimer{Enabled: true, Timezone: "UTC", Close: ledEndpoint(close), Open: ledEndpoint(open)}
	}
	if ledInput(row.Input, "fail", false) {
		b, _ := json.Marshal(ap)
		ap = cweng.APStatus{}
		if err := json.Unmarshal(b, &ap); err != nil {
			t.Fatal(err)
		}
	}
	cfg.APDefaults = o
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	s := m.ledStateLocked(ap, o)
	defaultStatus, defaultSent := uint8(0), uint32(0)
	if row.Kind == "standby" || row.Kind == "offline" {
		defaultStatus, defaultSent = 2, 1
	}
	s.Status, s.Sent, s.Run = ledInput(row.Input, "status", defaultStatus), ledInput(row.Input, "sent", defaultSent) != 0, state
	m.mu.Unlock()
	return m, f, ap, o, ledClock(ledInput(row.Input, "clock", []int{0, 12, 0, 0}))
}

func TestLEDEchoActionsAndTimersMatchOriginalInstructions(t *testing.T) {
	for i, row := range ledOracleRows(t) {
		if row.Kind == "plan" {
			continue
		}
		t.Run(fmt.Sprintf("%s_%d", row.Kind, i), func(t *testing.T) {
			m, f, ap, o, now := ledOracleFixture(t, row)
			timerReference := now
			var d *runtimeControlDelivery
			var n func()
			var err error
			switch row.Kind {
			case "echo":
				if string(row.Input["report"]) != "null" {
					m.observeLEDEchoAt(ap.ID, ap.ConnectedAt, ledInput(row.Input, "report", uint32(1)), now)
				}
			case "action":
				m.mu.Lock()
				d, n, err = m.updateLEDLocked(ap, o, row.Operation == 1, now)
				m.mu.Unlock()
				if (err != nil) != ledInput(row.Input, "fail", false) {
					t.Fatal("native immediate action boundary differs", err)
				}
				finishLEDNotifications(m, []*runtimeControlDelivery{d}, []func(){n})
			case "edit":
				m.mu.Lock()
				before := m.config
				after := before
				if ledInput(row.Input, "scheduled", false) {
					m.armLEDPlanLocked(m.ledStates[ap.ID], o, now)
				}
				nextOptions := cloneOptions(o)
				if raw, ok := row.Changes["configured"]; ok {
					var value uint32
					_ = json.Unmarshal(raw, &value)
					nextOptions.NativeLEDValue = &value
				}
				if raw, ok := row.Changes["sync"]; ok {
					var value bool
					_ = json.Unmarshal(raw, &value)
					nextOptions.LEDWiFiSync = &value
				}
				if raw, ok := row.Changes["scheduled"]; ok {
					var value bool
					_ = json.Unmarshal(raw, &value)
					if nextOptions.LEDTimer == nil {
						nextOptions.LEDTimer = &APLEDTimer{Timezone: "UTC", Close: ledEndpoint([]int{7, 23, 0, 0}), Open: ledEndpoint([]int{7, 6, 0, 0})}
					}
					nextOptions.LEDTimer.Enabled = value
				}
				after.APDefaults = nextOptions
				m.config = after
				m.syncAPTraversalLocked(after, false)
				ds, ns := m.submitLEDConfigurationAtLocked(before, now)
				if row.BaseChanged {
					var tail []func()
					d, tail = m.finishLEDBaseEditAtLocked(ap, !row.BaseFailed, now)
					ds = append(ds, d)
					ns = append(ns, tail...)
				}
				m.mu.Unlock()
				finishLEDNotifications(m, ds, ns)
			case "expiry", "clock_change", "standby", "offline":
				m.mu.Lock()
				s := m.ledStates[ap.ID]
				m.armLEDPlanLocked(s, o, now)
				var ds []*runtimeControlDelivery
				var ns []func()
				switch row.Kind {
				case "expiry":
					now = ledClock([]int{0, 23, 0, 0})
					timerReference = now
					ds, ns = m.fireLEDTimersLocked(now)
				case "clock_change":
					now = ledClock([]int{0, 6, 0, 0})
					if ledInput(row.Input, "master", true) && ledInput(row.Input, "state", uint8(2)) != 0 {
						timerReference = now
					}
					ds, ns = m.ledSystemTimeChangedLocked(now)
				case "standby":
					next := ap
					next.MultiLink = 2
					m.updateLEDLifecycleLocked(ap, next)
					m.known[ap.ID] = next
				case "offline":
					next := ap
					next.Online, next.State = false, "RESET"
					m.updateLEDLifecycleLocked(ap, next)
					m.known[ap.ID] = next
				}
				m.mu.Unlock()
				finishLEDNotifications(m, ds, ns)
			}
			if !ledInput(row.Input, "fail", false) {
				checksumReceiptBarrier(t, m, ap)
			}
			m.mu.Lock()
			s := *m.ledStates[ap.ID]
			m.mu.Unlock()
			if s.Configured != row.Output.Configured || s.Status != row.Output.Status || s.Sent != (row.Output.Sent != 0) {
				t.Fatal("native configured/status/sent differs", s, row.Output)
			}
			if ledSyncEnabled(ap, s.Profile) != row.Output.Sync || ledPlanEnabled(s.Profile) != row.Output.Scheduled {
				t.Fatal("native committed LED DB profile differs", s.Profile, row.Output)
			}
			if len(row.Output.Timers) == 0 {
				if s.Timer != nil {
					t.Fatal("native timer should be absent", s.Timer)
				}
			} else {
				want := row.Output.Timers[0]
				if s.Timer == nil || s.Timer.Operation != want.Operation || s.Timer.Due.Sub(timerReference) != time.Duration(want.Seconds)*time.Second {
					t.Fatal("native timer deadline/operation differs", s.Timer, now, want)
				}
			}
			if !ledInput(row.Input, "fail", false) {
				var values []uint32
				for _, value := range privateValues(f, 0x39) {
					values = append(values, binary.BigEndian.Uint32(value))
				}
				if len(values) != len(row.Output.Packets) || len(values) > 0 && !reflect.DeepEqual(values, row.Output.Packets) {
					t.Fatal("native39 payload/recipient differs", values, row.Output.Packets)
				}
			}
		})
	}
}

func TestLEDWeeklyPairExactSecondsAndTiesMatchOriginalTimer(t *testing.T) {
	for _, row := range ledOracleRows(t) {
		if row.Kind != "plan" {
			continue
		}
		p := APLEDTimer{Enabled: true, Timezone: "UTC", Close: ledEndpoint(row.Close), Open: ledEndpoint(row.Open)}
		on, op, delay := nativeLEDPlan(p, ledClock(row.Clock))
		want := row.Output.Timers[0]
		if on != (row.Current != 0) || op != want.Operation || delay != time.Duration(want.Seconds)*time.Second {
			t.Fatal("native weekly time calculation differs", row, on, op, delay)
		}
	}
}

func TestLEDFirstStatusReportOwnsInitializationAndMasterDoesNotReplayIt(t *testing.T) {
	m, e, f, ap, cfg := sendTimingFixture(t)
	off := false
	cfg.APDefaults.LED = &off
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	if len(privateValues(f, 0x39)) != 0 {
		t.Fatal("master base sent LED39 before first38")
	}
	e.OnLEDStatus(ap.ID, ap.ConnectedAt, 1)
	checksumReceiptBarrier(t, m, ap)
	values := privateValues(f, 0x39)
	if len(values) != 1 || binary.BigEndian.Uint32(values[0]) != 0 {
		t.Fatal("first echo did not send configured LED", values)
	}
	m.masterTimeSyncNeeded(ap)
	if err := m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	if len(privateValues(f, 0x39)) != 1 {
		t.Fatal("master callback replayed initialized LED")
	}
}

func TestLEDWiFiEventReleasesClientsAndPMKBeforeACKWithoutStationDelete(t *testing.T) {
	on := json.RawMessage("true")
	m, f, ap, o, _ := ledOracleFixture(t, ledOracleRow{Input: map[string]json.RawMessage{"sync": on, "status": json.RawMessage("1"), "sent": json.RawMessage("1")}})
	if _, err := m.allocate(ap.ID, "office", 1, 1); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: ap.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
	m.handlePMK(ap.ID, ap.ConnectedAt, false, capwap.PrivStaPMKReq{Operation: 0, Radio: 1, WLAN: 1, MAC: mac, PMKR0: [32]byte{1}})
	entered, _ := holdInterleaveACK(t, f)
	m.mu.Lock()
	d, n, err := m.updateLEDLocked(ap, o, false, time.Now())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	finishLEDNotifications(m, []*runtimeControlDelivery{d}, []func(){n})
	first := waitMasterRFPacket(t, entered)
	if count, _ := m.clients.RadioCount(ap.ID, 1); count != 0 {
		t.Fatal("event6 waited for LED ACK", count)
	}
	m.mu.Lock()
	_, result := m.pmks.Lookup(mobility.MAC(mac), "office", now.Add(120*time.Second))
	m.mu.Unlock()
	if result != 1 {
		t.Fatal("event6 failed to arm PMK deletion")
	}
	if code := m.checkAssociation(ap.ID, 1, 1, mac, nil, nil); code != 0x25 {
		t.Fatalf("LED-closed DB association code = %x", code)
	}
	m.clients.AssociatePMK(cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: ap.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: time.Now()})
	if count, _ := m.clients.RadioCount(ap.ID, 1); count != 0 {
		t.Fatal("PMK path bypassed LED DB gate")
	}
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	state := m.ledStates[ap.ID].Status
	m.mu.Unlock()
	if state != 2 {
		t.Fatal("late LED refusal rolled back native DB status")
	}
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x12 {
			t.Fatal("event6 invented Delete Station packet")
		}
	}
}
