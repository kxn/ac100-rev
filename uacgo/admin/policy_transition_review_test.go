package admin

import (
	"context"
	"fmt"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/controllercfg"
)

func TestPolicyTransitionModeChangeStopsOldACKBatch(t *testing.T) {
	m, e, f, ap, _ := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<8) // general72
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	old := m.snapshot()
	if err := m.applyAPManagement(ctx, ap, old); err != nil {
		t.Fatal(err)
	}
	m.applyBalance(ctx, ap, old)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	start := len(sendTimingEvents(f))
	entered, release := holdInterleaveACK(t, f)
	done := make(chan struct{})
	go func() { defer close(done); m.reconcileAP(ctx, ap, old) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("RF never reached AP")
	}
	m.mu.Lock()
	next := m.config
	p := *next.Mobility
	p.NetworkMode, p.CurrentMode = 1, 1
	next.Mobility = &p
	next.Version++
	err := m.persistConfigLocked(next, managementAPEvent)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	release(packet)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old batch never finished")
	}
	// RF/WLAN packets already accepted before the edit remain in the FIFO.
	// They must not permit this revoked batch to start later runtime callbacks.
	for _, typ := range sendTimingEvents(f)[start:] {
		// The committed writer itself has already queued its new9d/57/ACS.
		//55 and41 are not part of that operation and cannot come from
		// the revoked worker after its old RF/WLAN receipt returns.
		if typ == 0x55 || typ == 0x41 {
			t.Fatal("old mode continued after committed mode switch", sendTimingEvents(f))
		}
	}
	m.reconcileAP(ctx, ap, m.snapshot())
	checksumReceiptBarrier(t, m, ap)
	expireChecksumTimers(t, m)
	events := sendTimingEvents(f)
	mode, radio, roam, marker := -1, -1, -1, -1
	for i, typ := range events {
		if typ == 0x9d {
			mode = i
		}
		if typ == 0x404 {
			radio = i
		}
		if typ == 0x57 {
			roam = i
		}
		if typ == 0x41 {
			marker = i
		}
	}
	// wireless_network_mode_change_handle sends9d then57 before its caller
	// redistributes RF. This differs from normal master initialization.
	if mode < 0 || roam <= mode || radio <= roam || marker <= radio {
		t.Fatal("new mode lost9d/57-before-RF/commit order", events)
	}
}

func TestPolicyTransitionStaleSnapshotCannotAcquireFreshEpoch(t *testing.T) {
	m, e, f, ap, _ := sendTimingFixture(t)
	old := m.snapshot()
	m.mu.Lock()
	next := m.config
	channel := 11
	next.Radios = []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &channel}}
	next.Version++
	err := m.persistConfigLocked(next, managementAPEvent)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, old)
	checksumReceiptBarrier(t, m, ap)
	if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
		t.Fatal(err)
	}
	if got := sendTimingEvents(f); len(got) != 0 {
		t.Fatal("stale snapshot acquired the latest epoch", got)
	}
	m.reconcileAP(ctx, ap, m.snapshot())
	checksumReceiptBarrier(t, m, ap)
	f.mu.Lock()
	defer f.mu.Unlock()
	found := false
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x404 {
				found = true
				if el.Value[2] != 11 {
					t.Fatal("new epoch sent stale channel", el.Value)
				}
			}
		}
	}
	if !found {
		t.Fatal("fresh configuration did not send RF")
	}
}

func TestPolicyTransitionCompletedModeChangeDoesNotReorderLaterMaster(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<8)
	m.mu.Lock()
	m.known[ap.ID] = ap
	p := *cfg.Mobility
	p.NetworkMode = 1
	cfg.Mobility = &p
	m.config = cfg
	next := cfg
	compatibility := *cfg.Mobility
	compatibility.NetworkMode = 2
	next.Mobility = &compatibility
	next.Version++
	err := m.persistConfigLocked(next, managementAPEvent)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m.reconcileAP(ctx, ap, m.snapshot())
	checksumReceiptBarrier(t, m, ap)
	for cycle := 0; cycle < 64; cycle++ {
		start := len(sendTimingEvents(f))
		m.masterTimeSyncNeeded(ap)
		m.reconcileAP(ctx, ap, m.snapshot())
		checksumReceiptBarrier(t, m, ap)
		events := sendTimingEvents(f)[start:]
		stats, roam := -1, -1
		for i, typ := range events {
			if typ == 0x9d {
				t.Fatal("completed compatibility transition leaked9d into later master callback", cycle, events)
			}
			if typ == 0x41 {
				t.Fatal("matching master manufactured another commit", cycle, events)
			}
			if typ == 0x55 {
				stats = i
			}
			if typ == 0x57 {
				roam = i
			}
		}
		if stats < 0 || roam <= stats {
			t.Fatal("old mode transition moved57 before55 on later master", cycle, events)
		}
	}
}

func TestPolicyTransitionMetadataDoesNotInterruptRadio(t *testing.T) {
	for _, kind := range []string{"client-label", "ap-name", "resources"} {
		t.Run(kind, func(t *testing.T) {
			m, e, f, ap, cfg := sendTimingFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ctx, _, _ = m.masterPolicyContext(ctx, ap)
			entered, release := holdInterleaveACK(t, f)
			done := make(chan struct{})
			go func() { defer close(done); m.reconcileRadio(ctx, ap, cfg.Radios[0], cfg) }()
			var packet *capwap.ParsedPacket
			select {
			case packet = <-entered:
			case <-ctx.Done():
				t.Fatal("RF never reached AP")
			}
			m.mu.Lock()
			next := m.config
			switch kind {
			case "client-label":
				next.ClientLabels = map[string]ClientLabel{"02:01:02:03:04:05": {Name: "test-label"}}
			case "ap-name":
				setAPName(&next, ap.ID, "test-name")
			case "resources":
				r := controllercfg.Defaults()
				r.CommandQueueDepth++
				next.Resources = &r
			}
			next.Version++
			err := m.persistConfigLocked(next, managementAPEvent)
			m.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			release(packet)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("RF ACK never finished")
			}
			waitRadioSubmission(t, m, ap, 1)
			m.mu.Lock()
			applied := m.applied[ap.ID+"/radio:1"]
			m.mu.Unlock()
			if applied == "" {
				t.Fatal("metadata update discarded a valid RF completion", kind)
			}
			m.reconcileAP(ctx, ap, cfg)
			checksumReceiptBarrier(t, m, ap)
			if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, typ := range sendTimingEvents(f) {
				if typ == 0x404 {
					count++
				}
			}
			if count != 1 {
				t.Fatal("metadata caused RF to be resent", count)
			}
		})
	}
}

func TestPolicyTransitionRuntimeEditsSupersedeOldRoaming(t *testing.T) {
	for _, kind := range []string{"roam-parameters"} {
		t.Run(kind, func(t *testing.T) {
			m, e, f, ap, cfg := sendTimingFixture(t)
			ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
			m.mu.Lock()
			next := m.config
			p := *next.Mobility
			p.Default.Difference++
			next.Mobility = &p
			next.Version++
			err := m.persistConfigLocked(next, managementAPEvent)
			m.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			m.applyReporting(ctx, ap, cfg)
			m.applyMobility(ctx, ap, cfg)
			m.commitAP(ctx, ap, cfg)
			c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := e.Request(c, ap.ID, 7, nil); err != nil {
				t.Fatal(err)
			}
			if got := sendTimingEvents(f); len(got) != 0 {
				t.Fatal("runtime edit allowed stale55/57/41", kind, got)
			}
			m.reconcileAP(c, ap, m.snapshot())
			checksumReceiptBarrier(t, m, ap)
			f.mu.Lock()
			defer f.mu.Unlock()
			found := false
			for _, packet := range f.packets {
				for _, el := range packet.Elements {
					if el.Type != 0x25 || len(el.Value) < 10 {
						continue
					}
					typ := capwap.Uint16BE(el.Value[6:8])
					if typ == 0x57 && kind == "roam-parameters" {
						found = true
						if string(el.Value[10:]) != string(roamingParametersFor(ap.ID, next).wire()) {
							t.Fatal("fresh batch sent stale roam settings")
						}
					}

				}
			}
			if !found {
				t.Fatal("fresh runtime control absent", kind)
			}
		})
	}
}

func TestPolicyTransitionAcceptedModeWriteDoesNotRetryOnNegativeACK(t *testing.T) {
	for _, typ := range []uint16{0x9d, 0x57} {
		t.Run(fmt.Sprintf("private-%x", typ), func(t *testing.T) {
			m, _, f, ap, cfg := sendTimingFixture(t)
			ap.GeneralCapabilities = append(ap.GeneralCapabilities, 0, 1<<8)
			m.mu.Lock()
			m.known[ap.ID] = ap
			m.mu.Unlock()
			// The earlier native master callback has already sent66 before
			// this independent global9d/57 transition is invoked.
			m.applyBalance(context.Background(), ap, cfg)
			m.queueRoamingWorkingChannels(context.Background(), ap)
			checksumReceiptBarrier(t, m, ap)
			f.mu.Lock()
			f.rejectPrivate, f.rejectCount = typ, 1
			f.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			m.mu.Lock()
			m.broadcastModeChangeLocked()
			m.mu.Unlock()
			checksumReceiptBarrier(t, m, ap)
			if m.modeBroadcast.Result != 0 {
				t.Fatal("late negative ACK changed the native global return")
			}
			m.mu.Lock()
			for _, kind := range []string{"roaming-mode", "roaming"} {
				key := ap.ID + "/" + kind
				st := m.status[key]
				st.At = time.Now().Add(-time.Minute)
				m.status[key] = st
			}
			m.mu.Unlock()
			before := len(sendTimingEvents(f))
			if !m.applyMobility(ctx, ap, cfg) {
				t.Fatal("accepted event lost its submission result")
			}
			checksumReceiptBarrier(t, m, ap)
			if len(sendTimingEvents(f)) != before {
				t.Fatal("negative ACK created a business retry")
			}

		})
	}
}

func TestPolicyTransitionGlobalModeTargetsMatchNativeAddressFilter(t *testing.T) {
	for _, kind := range []string{"standby", "encapsulated-router", "sensor"} {
		t.Run(kind, func(t *testing.T) {
			m, _, _, ap, cfg := sendTimingFixture(t)
			switch kind {
			case "standby":
				ap.GeneralCapabilities[0] |= 1 << 4
				ap.MultiLinkSet, ap.MultiLink = true, 0
			case "encapsulated-router":
				ap.Encapsulated, ap.ProductType = true, 1
			case "sensor":
				ap.ProductType = 2
			}
			m.mu.Lock()
			m.known[ap.ID] = ap
			high := *cfg.Mobility
			high.NetworkMode = 1
			cfg.Mobility = &high
			m.config = cfg
			next := cfg
			compatible := high
			compatible.NetworkMode = 2
			next.Mobility = &compatible
			err := m.persistConfigLocked(next, managementAPEvent)
			selected := m.runtimeControls[ap.ID+"/roaming-mode"] != nil || m.runtimeControls[ap.ID+"/roaming"] != nil
			m.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if selected {
				t.Fatal("global mode producer selected AP excluded by native master/0x15f0000 address filter", kind)
			}
		})
	}
}
