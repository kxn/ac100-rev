package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
	"uacgo/vendorbackup"
)

func multicastPacketTypes(f *deferredAP) []uint16 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []uint16
	for _, p := range f.packets {
		for _, e := range p.Elements {
			if e.Type == 0x400 || e.Type == 0x403 {
				out = append(out, e.Type)
			}
			if e.Type == 0x25 && len(e.Value) >= 10 {
				typ := binary.BigEndian.Uint16(e.Value[6:])
				if typ >= 0x70 && typ <= 0x74 {
					out = append(out, typ)
				}
			}
		}
	}
	return out
}

func TestWLANMulticastCollectorsUseLogicalBindingsAndNativeGates(t *testing.T) {
	m, _, ap, cfg := wlanStreamFixture(t)
	ap.GeneralCapabilities = []uint32{1 << 4, 1 << 11}
	for i := range cfg.Services {
		o := serviceOptions(cfg.Services[i])
		o.Multicast = &MulticastOptions{Snooping: i != 1, Query: i == 1}
		cfg.Services[i].Options = &o
	}
	cfg.Services[2].Enabled = false
	for _, cap63 := range []bool{false, true} {
		if cap63 {
			ap.GeneralCapabilities[1] |= 1 << 31
		}
		m.mu.Lock()
		m.config, m.known[ap.ID] = cfg, ap
		m.assignments[ap.ID] = map[string]map[uint8]uint8{"first": {2: 3}, "earlier": {1: 2}, "middle": {2: 1}}
		els := m.wlanMulticastSwitchElementsLocked(ap)
		m.mu.Unlock()
		wantSnoop, wantQuery := []byte{0, 0, 0, 2, 1, 2, 0, 2, 3, 1}, []byte{0, 0, 0, 2, 1, 2, 1, 2, 3, 0}
		if cap63 {
			wantSnoop, wantQuery = []byte{0, 0, 0, 3, 1, 2, 0, 2, 1, 1, 2, 3, 1}, []byte{0, 0, 0, 3, 1, 2, 1, 2, 1, 0, 2, 3, 0}
		}
		if len(els) != 2 || !bytes.Equal(els[0].Value[10:], wantSnoop) || !bytes.Equal(els[1].Value[10:], wantQuery) {
			t.Fatal("native collector order/enable gate differs", cap63, els)
		}
	}
	m.mu.Lock()
	disabled := false
	m.config.Radios = []RadioSetting{{AP: ap.ID, Radio: 2, Enabled: &disabled}}
	els := m.wlanMulticastSwitchElementsLocked(ap)
	delete(m.assignments, ap.ID)
	empty := m.wlanMulticastSwitchElementsLocked(ap)
	ap.GeneralCapabilities[1] &^= 1 << 11
	unsupported := m.wlanMulticastSwitchElementsLocked(ap)
	m.mu.Unlock()
	if !bytes.Equal(els[0].Value[10:], []byte{0, 0, 0, 1, 1, 2, 0}) || len(empty) != 2 || !bytes.Equal(empty[0].Value[10:], []byte{0, 0, 0, 0}) || len(unsupported) != 0 {
		t.Fatal("disabled RD, empty collector or capacity43 gate differs")
	}
}

func TestWLANMulticastMasterAndDrainAreIndependentOfNegativeACK(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ap.GeneralCapabilities = []uint32{1 << 4, 1 << 11}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0x71, 1
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	if err := m.apply(ctx, ap, cfg.Services[0], cfg); err != nil {
		t.Fatal("independent IGMP failure aborted WLAN", err)
	}
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	want := []uint16{0x400, 0x70, 0x72, 0x71, 0x73, 0x400, 0x400, 0x71, 0x73}
	if got := multicastPacketTypes(f); !reflect.DeepEqual(got, want) {
		t.Fatal("native worker/independent helper ordering differs", got, want)
	}
	for _, s := range cfg.Services {
		for _, el := range wlanAddExtraElements(s, 1, ap) {
			typ := binary.BigEndian.Uint16(el.Value[6:])
			if typ >= 0x70 && typ <= 0x73 {
				t.Fatal("IGMP producer still embedded in WLAN ADD")
			}
		}
	}
}

func TestWLANMulticastDrainArmsTimerBeforeSwitchACK(t *testing.T) {
	m, f, ap, _, expected := nativeDeletionChecksumFixture(t)
	entered := make(chan *capwap.ParsedPacket, 1)
	f.mu.Lock()
	f.dropACK = true
	f.onCommand = func(p *capwap.ParsedPacket) {
		f.mu.Lock()
		f.dropACK = true
		f.mu.Unlock()
		for _, e := range p.Elements {
			if e.Type == 0x25 && binary.BigEndian.Uint16(e.Value[6:]) == 0x71 {
				entered <- p
				return
			}
		}
		ack, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
		ack.Control.SeqNum = p.Control.SeqNum
		ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
		_, _ = f.conn.Write(ack.Assemble())
	}
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.deleteUnboundWLANs(ctx, ap); err != nil {
		t.Fatal(err)
	}
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-ctx.Done():
		t.Fatal("no snooping collector packet")
	}
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	armed := timer != nil && timer.Pending != nil && timer.Pending.Sum == expected
	m.mu.Unlock()
	if !armed {
		t.Fatal("empty worker waited for switch ACK before arming native timer")
	}
	f.mu.Lock()
	f.dropACK = false
	f.onCommand = nil
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(held.Control.MsgType + 1)
	ack.Control.SeqNum = held.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 1}}}
	_, _ = f.conn.Write(ack.Assemble())
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	got := multicastPacketTypes(f)
	if len(got) < 2 || got[len(got)-1] != 0x73 {
		t.Fatal("failed snoop collector cancelled query collector", got)
	}
}

func TestWLANMulticastGlobalsUseIndependentUCIAndDoNotRebuildWLAN(t *testing.T) {
	a := &vendorbackup.Archive{UCI: map[string][]vendorbackup.Section{"apmng_wserv": {{Name: "igmp_settings", Values: map[string][]string{"igmp_2g_rate": {"11"}, "igmp_5g_rate": {"24"}, "igmp_query_interval": {"300"}, "igmp_max_resp_time": {"20"}, "igmp_snooping_enable": {"off"}}}}}}
	cfg := Config{Services: []Service{{ID: "s", SSID: "independent", Security: "open", Enabled: true, Options: &WirelessOptions{Encoding: "utf-8", Multicast: &MulticastOptions{ConfigureGlobal: true, GlobalSnooping: true, Snooping: true, Rate2G: 1, Rate5G: 6, QueryInterval: 60, MaxResponse: 10}}}}}
	if err := convertVendorGlobals(a, &cfg, &VendorImportReport{}, -1); err != nil {
		t.Fatal(err)
	}
	x, err := multicastGlobalOptions(cfg)
	if err != nil || x.QueryInterval != 300 || x.Rate2G != 11 || x.Rate5G != 24 || x.GlobalSnooping || cfg.Services[0].Options.Multicast.QueryInterval != 60 {
		t.Fatal("SQL rows overwrote global UCI source or restore changed rows", x, err)
	}
	ap := cweng.APStatus{Radios: 3, GeneralCapabilities: []uint32{0, 1 << 11}}
	els := multicastParameterElements(x, ap)
	if !bytes.Equal(els[0].Value[10:], []byte{0, 0, 3, 1, 0, 11, 2, 0, 24, 3, 0, 24}) || !bytes.Equal(els[1].Value[10:], []byte{1, 44, 20}) {
		t.Fatal("global radio list differs", els)
	}
	before := cfg
	cfg.Multicast = clonePtr(cfg.Multicast)
	cfg.Multicast.QueryInterval = 257
	cfg = prepareMulticastGlobalUpdate(before, cfg)
	if cfg.Services[0].Options.Multicast.QueryInterval != 257 || before.Services[0].Options.Multicast.QueryInterval != 60 || !cfg.Services[0].Options.Multicast.Snooping || wirelessConfigKey(cfg) != wirelessConfigKey(before) || serviceVersion(cfg.Services[0], ap, cfg) != serviceVersion(before.Services[0], ap, before) {
		t.Fatal("global DB propagation mutated snapshot or triggered WLAN rebuild")
	}
	unchanged := before
	promoteServiceMulticastGlobal(&unchanged, &before.Services[0], before.Services[0])
	if unchanged.Multicast.QueryInterval != 300 {
		t.Fatal("unrelated SQL service edit replaced UCI globals")
	}
	edited := cfg.Services[0]
	edited.Options = clonePtr(edited.Options)
	edited.Options.Multicast = clonePtr(edited.Options.Multicast)
	edited.Options.Multicast.QueryInterval = 500
	promoteServiceMulticastGlobal(&cfg, &before.Services[0], edited)
	if cfg.Multicast.QueryInterval != 500 {
		t.Fatal("existing service editor did not update canonical global source")
	}
	withoutOptions := Config{Services: []Service{{ID: "defaults", SSID: "defaults", Security: "open", Enabled: true}}}
	withGlobal := withoutOptions
	withGlobal.Multicast = &x
	withGlobal = prepareMulticastGlobalUpdate(withoutOptions, withGlobal)
	if wirelessConfigKey(withGlobal) != wirelessConfigKey(withoutOptions) || serviceVersion(withGlobal.Services[0], ap, withGlobal) != serviceVersion(withoutOptions.Services[0], ap, withoutOptions) {
		t.Fatal("propagating globals materialized defaults as a WLAN change")
	}
}

func TestWLANMulticastLiveGlobalCallbackArmsWithoutACKOrWLANRebuild(t *testing.T) {
	m, f, ap := multicastDispatchFixture(t)
	initial, _ := multicastGlobalOptions(Config{})
	m.mu.Lock()
	m.config.Multicast = &initial
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.inventoryMu.Lock()
	m.mu.Lock()
	m.queueMulticastParametersLocked(ctx, ap)
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	entered, release := holdInterleaveACK(t, f)
	next := m.snapshot()
	next.Multicast = clonePtr(next.Multicast)
	next.Multicast.QueryInterval = 257
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m.applyPendingMulticastParameters(ctx, ap)
	var held *capwap.ParsedPacket
	select {
	case held = <-entered:
	case <-ctx.Done():
		t.Fatal("global change did not submit its independent command")
	}
	if len(held.Elements) != 1 || binary.BigEndian.Uint16(held.Elements[0].Value[6:]) != 0x72 || !bytes.Equal(held.Elements[0].Value[10:], []byte{1, 1, 10}) {
		t.Fatal("query-only change replayed snooping/WLAN", held)
	}
	m.mu.Lock()
	timer := m.checksumTimers[ap.ID]
	armed := timer != nil && timer.Pending != nil
	_, pending := m.multicastParamChanges[ap.ID]
	m.mu.Unlock()
	if !armed || pending {
		t.Fatal("global callback waited for ACK to consume change and arm timer")
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(held)
	if _, err := m.engine.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
}
