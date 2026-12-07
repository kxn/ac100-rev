package admin

import (
	"context"
	"encoding/binary"
	"math/bits"
	"sync"
	"testing"
	"time"

	"uacgo/capwap"
	"uacgo/cweng"
)

func TestWorkingChannelConcurrentCallbacksNeverRestoreOlderBitmap(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{1 << 25}
	ap.SubCapabilities = map[uint16]uint32{25: 1}
	cfg := Config{Radios: []RadioSetting{{AP: ap.ID, Radio: 1}}, Services: []Service{{ID: "office", Enabled: true, Radios: RadioList{1}}}}
	m.mu.Lock()
	m.known = map[string]cweng.APStatus{ap.ID: ap}
	m.assignments = WLANAssignments{ap.ID: {"office": {1: 1}}}
	m.config = cfg
	m.mu.Unlock()
	var workers sync.WaitGroup
	for channel := uint8(1); channel <= 24; channel++ {
		m.mu.Lock()
		latest := m.known[ap.ID]
		latest.RadioStatus = []cweng.RadioStatus{{Radio: 1, Channel: channel}}
		m.known[ap.ID] = latest
		m.mu.Unlock()
		for worker := 0; worker < 8; worker++ {
			workers.Add(1)
			go func() { defer workers.Done(); m.syncWorkingChannels(context.Background()) }()
		}
	}
	workers.Wait()
	m.syncWorkingChannels(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A real FIFO barrier completes after every notification already queued.
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	last := 0
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			payload, ok := privateEnvelopeValue(el.Value, 0xc0)
			if el.Type != 0x25 || !ok {
				continue
			}
			if len(payload) != 36 {
				t.Fatal("unexpected per-SSID bitmap length", len(payload))
			}
			word := binary.BigEndian.Uint32(payload[12:16])
			if bits.OnesCount32(word) != 1 {
				t.Fatal("unexpected channel set", word)
			}
			channel := bits.TrailingZeros32(word)
			if channel <= last {
				t.Fatal("stale/duplicate snapshot followed newer driver channel", last, channel)
			}
			last = channel
		}
	}
	if last != 24 {
		t.Fatal("last driver channel was not propagated", last)
	}
}

func TestWorkingChannelValueMatchesFirmwareBitmap(t *testing.T) {
	intp := func(v int) *int { return &v }
	aps := []cweng.APStatus{
		{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}, {Radio: 2, Channel: 40}}},
		{ID: "b", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}, {Radio: 2, Channel: 149}}},
		{ID: "c", Online: false, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 11}}},
	}
	cfg := Config{Radios: []RadioSetting{
		{AP: "a", Radio: 1, Channel: intp(6)},
		{AP: "a", Radio: 2, Channel: intp(40)},
		{AP: "b", Radio: 1, Channel: intp(6)},
		{AP: "b", Radio: 2, Channel: intp(149)},
		{AP: "c", Radio: 1, Channel: intp(11)},
	}}
	v := workingChannelValue(aps, cfg)
	for _, ch := range []int{6, 40, 149} {
		if v[ch>>5]&(1<<(ch&31)) == 0 {
			t.Fatalf("channel %d not set: %v", ch, v)
		}
	}
	if v[11>>5]&(1<<(11&31)) != 0 {
		t.Fatalf("offline AP channel 11 must not stay set: %v", v)
	}
	wire := v.AssembleValue()
	if len(wire) != 24 {
		t.Fatalf("wire length = %d, want 24", len(wire))
	}
	if got := binary.BigEndian.Uint32(wire[0:]); got != v[0] {
		t.Fatalf("first word = %#x, want %#x", got, v[0])
	}
}

func TestWorkingChannelValueUsesConfiguredChannelBeforeReport(t *testing.T) {
	intp := func(v int) *int { return &v }
	aps := []cweng.APStatus{{ID: "new", Online: true}}
	cfg := Config{Radios: []RadioSetting{{AP: "new", Radio: 2, Channel: intp(100)}}}
	v := workingChannelValue(aps, cfg)
	if v[100>>5]&(1<<(100&31)) == 0 {
		t.Fatalf("configured channel 100 not set before the first radio report: %v", v)
	}
}

func TestWorkingChannelValueFallsBackToReportedAutoChannel(t *testing.T) {
	zero := 0
	aps := []cweng.APStatus{{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 44}}}}
	v := workingChannelValue(aps, Config{Radios: []RadioSetting{{AP: "a", Radio: 1, Channel: &zero}}})
	if v[44>>5]&(1<<(44&31)) == 0 {
		t.Fatalf("reported auto channel 44 not set: %v", v)
	}
}

func TestWorkingChannelValueSkipsDisabledRadioReport(t *testing.T) {
	disabled := false
	aps := []cweng.APStatus{{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 11}}}}
	cfg := Config{Radios: []RadioSetting{{AP: "a", Radio: 1, Enabled: &disabled}}}
	v := workingChannelValue(aps, cfg)
	if v[11>>5]&(1<<(11&31)) != 0 {
		t.Fatalf("disabled radio channel 11 must not be set: %v", v)
	}
}

func TestWorkingChannelElementsUsePerSSIDForSubCapability(t *testing.T) {
	intp := func(v int) *int { return &v }
	ap := cweng.APStatus{
		ID:                  "ap",
		Online:              true,
		GeneralCapabilities: []uint32{1 << 25},
		SubCapabilities:     map[uint16]uint32{25: 1},
	}
	cfg := Config{
		Radios:   []RadioSetting{{AP: "ap", Radio: 2, Channel: intp(36)}},
		Services: []Service{{ID: "s", WLAN: 1, SSID: "test", Enabled: true, Radios: RadioList{2}}},
	}
	bitmap := workingChannelValue([]cweng.APStatus{ap}, cfg)
	item, els := workingChannelElements(ap, cfg, bitmap, WLANAssignments{"ap": {"s": {2: 1}}}, map[string]capwap.PrivApWorkingChannelList{"s": bitmap})
	if item != "working-channels-by-ssid" || len(els) != 1 {
		t.Fatalf("item=%q elements=%d, want per-SSID 0xc0", item, len(els))
	}
	v := els[0].Value
	if len(v) < 10 || binary.BigEndian.Uint16(v[6:]) != 0xc0 {
		t.Fatalf("element type is not 0xc0: %x", v)
	}
	l := int(binary.BigEndian.Uint16(v[8:]))
	payload := v[10 : 10+l]
	if len(payload) != 5+31 {
		t.Fatalf("payload length = %d, want 36", len(payload))
	}
	if payload[0] != 2 || binary.BigEndian.Uint32(payload[1:5]) != 31 {
		t.Fatalf("payload header = %x", payload[:5])
	}
	rec := payload[5:]
	if rec[0] != 1 || binary.BigEndian.Uint32(rec[1:5]) != 0x1a || rec[5] != 9 || rec[6] != 0x18 {
		t.Fatalf("record = %x", rec[:7])
	}
	if bitmap[36>>5]&(1<<(36&31)) == 0 {
		t.Fatalf("channel 36 missing from bitmap: %v", bitmap)
	}
}

func TestWorkingChannelElementsKeep0x66WithoutSubCapability(t *testing.T) {
	ap := cweng.APStatus{ID: "ap", Online: true, GeneralCapabilities: []uint32{1 << 25}}
	item, els := workingChannelElements(ap, Config{}, capwap.PrivApWorkingChannelList{}, nil, nil)
	if item != "working-channels" || len(els) != 1 {
		t.Fatalf("item=%q elements=%d, want 0x66", item, len(els))
	}
	if got := binary.BigEndian.Uint16(els[0].Value[6:]); got != 0x66 {
		t.Fatalf("element type = %#x, want 0x66", got)
	}
}

// A DFS/driver channel move changes discovery input even when the requested
// fixed channel has not changed. An unavailable report removes that radio.
func TestWorkingChannelActualReportReplacesRequested(t *testing.T) {
	requested := 36
	ap := cweng.APStatus{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 2, Channel: 100}}}
	cfg := Config{Radios: []RadioSetting{{AP: "a", Radio: 2, Channel: &requested}}}
	v := workingChannelValue([]cweng.APStatus{ap}, cfg)
	var want capwap.PrivApWorkingChannelList
	want[100>>5] = 1 << (100 & 31)
	if v != want {
		t.Fatalf("requested channel leaked into actual channel set: got %v want %v", v, want)
	}
	for _, unavailable := range []uint8{0, 255} {
		ap.RadioStatus[0].Channel = unavailable
		if got := workingChannelValue([]cweng.APStatus{ap}, cfg); got != (capwap.PrivApWorkingChannelList{}) {
			t.Fatalf("unavailable report %d retained a channel: %v", unavailable, got)
		}
	}
}

func TestWorkingChannelSetsAreSpecificToServiceAndLiveBinding(t *testing.T) {
	aps := []cweng.APStatus{
		{ID: "a", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 6}}},
		{ID: "b", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 2, Channel: 100}}},
	}
	cfg := Config{Services: []Service{
		{ID: "office", Enabled: true, Radios: RadioList{1}},
		{ID: "guest", Enabled: true, Radios: RadioList{2}},
	}}
	assign := WLANAssignments{"a": {"office": {1: 3}}, "b": {"guest": {2: 1}, "office": {2: 4}}}
	sets := serviceWorkingChannels(aps, cfg, assign)
	var office, guest capwap.PrivApWorkingChannelList
	office[0] = 1 << 6
	guest[100>>5] = 1 << (100 & 31)
	if sets["office"] != office || sets["guest"] != guest {
		t.Fatalf("services shared unrelated channels: %v", sets)
	}
	aps[1].Online = false
	if got := serviceWorkingChannels(aps, cfg, assign)["guest"]; got != (capwap.PrivApWorkingChannelList{}) {
		t.Fatalf("offline service channel retained: %v", got)
	}
	cfg.Services[0].Deleting = true
	if got := serviceWorkingChannels(aps, cfg, assign)["office"]; got != (capwap.PrivApWorkingChannelList{}) {
		t.Fatalf("deleting service retained a channel: %v", got)
	}
}

func TestWorkingChannelNotificationTracksSlotsAndPeerDepartureWithoutACK(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{1 << 25}
	ap.SubCapabilities = map[uint16]uint32{25: 1}
	ap.RadioStatus = []cweng.RadioStatus{{Radio: 1, Channel: 6}}
	peer := cweng.APStatus{ID: "peer", Online: true, RadioStatus: []cweng.RadioStatus{{Radio: 1, Channel: 11}}}
	cfg := Config{Radios: []RadioSetting{{AP: ap.ID, Radio: 1}}, Services: []Service{{ID: "office", Enabled: true, Radios: RadioList{1}}}}
	m.known = map[string]cweng.APStatus{ap.ID: ap, peer.ID: peer}
	m.assignments = WLANAssignments{ap.ID: {"office": {1: 1}}, peer.ID: {"office": {1: 1}}}
	m.config = cfg
	f.mu.Lock()
	f.dropAll = true // No ACK, including for one-way channel notifications.
	f.mu.Unlock()
	key := ap.ID + "/working-channels-by-ssid"
	wait := func(count int, slot byte, channels uint32) {
		t.Helper()
		until := time.Now().Add(time.Second)
		for {
			m.mu.Lock()
			state := m.status[key].State
			m.mu.Unlock()
			f.mu.Lock()
			n := len(f.packets)
			var payload []byte
			if n > 0 {
				payload = f.packets[n-1].Elements[0].Value
			}
			f.mu.Unlock()
			if n == count && state == "sent" {
				// Envelope(10), radio/length(5), local-slot/record header(7).
				if len(payload) != 46 || payload[15] != slot || binary.BigEndian.Uint32(payload[22:26]) != channels {
					t.Fatalf("wrong local slot or live service channel set: %x", payload)
				}
				return
			}
			if time.Now().After(until) {
				t.Fatalf("notification %d did not complete without ACK: count=%d state=%s", count, n, state)
			}
			time.Sleep(time.Millisecond)
		}
	}
	m.syncWorkingChannels(context.Background())
	wait(1, 1, 1<<6|1<<11)
	// No change must not repeat the notification; changing only the local
	// slot must invalidate its signature even though the global set is equal.
	m.syncWorkingChannels(context.Background())
	m.mu.Lock()
	m.assignments[ap.ID]["office"][1] = 3
	m.mu.Unlock()
	m.syncWorkingChannels(context.Background())
	wait(2, 3, 1<<6|1<<11)
	// Lifecycle callbacks must propagate without waiting for the 2s tick.
	m.mu.Lock()
	m.config = cfg
	m.mu.Unlock()
	// RUN now invokes the legacy AP's master callbacks too. This test
	// isolates the RD/WTP notification loop; do not also start an unrelated
	// full configuration commit on the intentionally non-ACKing fake AP.
	select {
	case <-m.configurationWake:
	default:
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	peer.Online = false
	m.observeAPState(peer)
	wait(3, 3, 1<<6)
	m.observeHighPerformanceRadio(ap.ID, ap.ConnectedAt, cweng.RadioStatus{Radio: 1, Channel: 100})
	// First word now contains no channels. The actual channel is checked
	// below in word3, before the fallback reconciliation tick.
	wait(4, 3, 0)
	f.mu.Lock()
	payload := f.packets[len(f.packets)-1].Elements[0].Value
	f.mu.Unlock()
	if binary.BigEndian.Uint32(payload[34:38]) != 1<<(100&31) {
		t.Fatalf("driver callback did not update peers' discovery input: %x", payload)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.batchRevision) != 0 {
		t.Fatalf("immediate notification dirtied deferred AP configuration: %v", m.batchRevision)
	}
}
