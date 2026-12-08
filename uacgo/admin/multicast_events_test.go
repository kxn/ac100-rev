package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
)

func multicastEventPackets(f *deferredAP) []capwap.Element {
	f.mu.Lock()
	defer f.mu.Unlock()
	var elements []capwap.Element
	for _, p := range f.packets {
		for _, e := range p.Elements {
			if e.Type == 0x25 && len(e.Value) >= 10 {
				typ := binary.BigEndian.Uint16(e.Value[6:])
				if typ == 0x70 || typ == 0x72 || typ == 0x74 {
					elements = append(elements, e)
				}
			}
		}
	}
	return elements
}

func saveMulticastGlobals(t *testing.T, m *Manager, edit func(*MulticastOptions)) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.config
	x, err := multicastGlobalOptions(next)
	if err != nil {
		t.Fatal(err)
	}
	edit(&x)
	next.Multicast = &x
	next.Version++
	if err := m.persistConfigLocked(next, managementUser); err != nil {
		t.Fatal(err)
	}
}

func TestMulticastEventsPreserveRapidAddClearAddBehindHeldACK(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release := holdInterleaveACK(t, f)
	if _, err := m.engine.QueueAP(ctx, ap, 7, nil); err != nil {
		t.Fatal(err)
	}
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-ctx.Done():
		t.Fatal("FIFO blocker not sent")
	}
	first := []MulticastGroup{{IP: "239.1.2.3", Enabled: true, Relay: true}}
	last := []MulticastGroup{{IP: "239.1.2.4", Enabled: true, Relay: false}}
	saveMulticastList(t, m, first)
	saveMulticastList(t, m, nil)
	saveMulticastList(t, m, last)
	m.applyPendingMulticastGroups(ctx, ap)
	m.mu.Lock()
	pending := len(m.multicastEvents)
	_, stillPending := m.multicastChanges[ap.ID]
	timer := m.checksumTimers[ap.ID]
	armed := timer != nil && timer.Pending != nil && timer.First != 0
	m.mu.Unlock()
	if pending != 0 || stillPending || !armed {
		t.Fatal("live callbacks waited for earlier ACK or lost timer", pending, stillPending, armed)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(held)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	want := [][]byte{multicastGroupValue(first), multicastGroupValue(nil), multicastGroupValue(last)}
	got := multicastEventPackets(f)
	if len(got) != len(want) {
		t.Fatal("native per-edit callbacks were merged", multicastDispatchCounts(f))
	}
	for i, e := range got {
		if binary.BigEndian.Uint16(e.Value[6:]) != 0x74 || !bytes.Equal(e.Value[10:], want[i]) {
			t.Fatal("collector snapshot/order changed", i, e.Value, want[i])
		}
	}
}

func TestMulticastEventsKeepCrossProducerOrderAndQuerySnapshots(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	saveMulticastGlobals(t, m, func(x *MulticastOptions) { x.QueryInterval = 257 })
	saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.2.3"}})
	saveMulticastGlobals(t, m, func(x *MulticastOptions) { x.DropUnknown = true })
	saveMulticastGlobals(t, m, func(x *MulticastOptions) { x.QueryInterval = 258 })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.applyPendingMulticastParameters(ctx, ap)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	want := []uint16{0x72, 0x74, 0x70, 0x72}
	got := multicastEventPackets(f)
	var types []uint16
	for _, e := range got {
		types = append(types, binary.BigEndian.Uint16(e.Value[6:]))
	}
	if !reflect.DeepEqual(types, want) || !bytes.Equal(got[0].Value[10:], []byte{1, 1, 10}) || !bytes.Equal(got[3].Value[10:], []byte{1, 2, 10}) {
		t.Fatal("live source selection/order/snapshot differs", types, got)
	}
}

func TestMulticastEventsSurviveMasterEpochAndDoNotSuppressMasterReplay(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	saveMulticastGlobals(t, m, func(x *MulticastOptions) { x.QueryInterval = 257 })
	m.masterTimeSyncNeeded(ap)
	m.applyPendingMulticastParameters(context.Background(), ap)
	m.prepareWLANBatch(context.Background(), ap, m.snapshot())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	want := []uint16{0x72, 0x70, 0x72, 0x71, 0x73}
	if got := multicastPacketTypes(f); !reflect.DeepEqual(got, want) {
		t.Fatal("new master discarded live callback or omitted unconditional replay", got, want)
	}
}

func TestMulticastEventsDoNotTransferToReplacementConnection(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	saveMulticastList(t, m, []MulticastGroup{{IP: "239.1.2.3", Enabled: true}})
	saveMulticastGlobals(t, m, func(x *MulticastOptions) { x.QueryInterval = 257 })
	m.mu.Lock()
	m.clearAPSessionLocked(ap.ID, ap.ConnectedAt)
	next := ap
	next.ConnectedAt = ap.ConnectedAt.Add(time.Second)
	m.known[ap.ID] = next
	remaining := len(m.multicastEvents)
	m.mu.Unlock()
	m.applyPendingMulticastParameters(context.Background(), next)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 || len(multicastEventPackets(f)) != 0 {
		t.Fatal("old callback reached a replacement connection")
	}
}

func TestMulticastEventsOrdinaryWLANDoesNotStealPendingGlobal(t *testing.T) {
	m, f, ap, _ := wlanStreamFixture(t)
	ap.GeneralCapabilities = []uint32{1 << 4, 1 << 11}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.wlanPacketStateLocked(ap).MulticastMaster = false
	m.mu.Unlock()
	saveMulticastGlobals(t, m, func(x *MulticastOptions) { x.QueryInterval = 257 })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := m.snapshot()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	if err := m.apply(ctx, ap, cfg.Services[0], cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	if len(multicastEventPackets(f)) != 0 {
		t.Fatal("ordinary WLAN worker emitted a master/global callback")
	}
	m.mu.Lock()
	pending := len(m.multicastEvents)
	m.mu.Unlock()
	if pending != 1 {
		t.Fatal("ordinary WLAN worker consumed live global event", pending)
	}
	m.applyPendingMulticastParameters(ctx, ap)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	got := multicastEventPackets(f)
	if len(got) != 1 || binary.BigEndian.Uint16(got[0].Value[6:]) != 0x72 {
		t.Fatal("live query callback lost or duplicated after WLAN drain", got)
	}
}

func TestMulticastEventsExplicitIntentRepeatsAndSelectsOnlyNativeCallback(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	x, _ := multicastGlobalOptions(Config{})
	x.GlobalSnooping = false
	s := Service{ID: "intent", SSID: "Callback", Security: "open", Enabled: true, Radios: RadioList{1}}
	o := serviceOptions(s)
	o.Multicast = &x
	s.Options = &o
	other := s
	other.ID, other.SSID, other.Enabled = "untouched", "Untouched", false
	other.NativeWLAN = &NativeWLANState{}
	other.NativeWLAN.put(506, 255)
	other.NativeWLAN.put(507, 255)
	other.NativeWLAN.put(515, 7)
	m.mu.Lock()
	for i := range ap.Capabilities {
		ap.Capabilities[i].MaxSSID = 2
	}
	m.known[ap.ID] = ap
	m.config.Services, m.config.Multicast = []Service{s, other}, &x
	m.mu.Unlock()
	for i, kind := range []string{"query", "query", "snoop"} {
		s = m.snapshot().Services[0]
		s.MulticastOperation = kind
		if i == 2 {
			s.Options.Multicast.QueryInterval = 300
			s.Options.Multicast.DropUnknown = true
		}
		w := callManagement(t, m, "POST", "services", s)
		if w.Code != 202 || bytes.Contains(w.Body.Bytes(), []byte("multicast_operation")) {
			t.Fatal("request intent rejected or leaked into stored service", w.Code, w.Body.String())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m.applyPendingMulticastParameters(ctx, ap)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	got := multicastEventPackets(f)
	var types []uint16
	for _, e := range got {
		types = append(types, binary.BigEndian.Uint16(e.Value[6:]))
	}
	if !reflect.DeepEqual(types, []uint16{0x72, 0x72, 0x70}) {
		t.Fatal("idempotent request was deduplicated or native selector ignored", types)
	}
	m.mu.Lock()
	leaked := m.config.multicastOperation != "" || m.config.Services[0].MulticastOperation != ""
	m.mu.Unlock()
	if leaked {
		t.Fatal("callback request intent became persistent policy")
	}
	stored := m.snapshot().Services[1].NativeWLAN
	if stored.Core[506-300] != 0 || stored.Core[507-300] != 1 || stored.Core[515-300] != 7 {
		t.Fatal("native global fanout preserved noncanonical global booleans or rewrote per-SSID byte", stored)
	}
	bad := m.snapshot()
	bad.Services[0].MulticastOperation = "query"
	if err := validateConfig(bad); err == nil {
		t.Fatal("restore accepted transient callback intent as policy")
	}
}
