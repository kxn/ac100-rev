package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
)

func earlyMasterPolicy(cfg Config, ap string, enabled bool) Config {
	cfg.BandNavigation = &BandNavigation{Enabled: enabled, Threshold5G: 20, Difference: 4, MaxFailures: 10}
	p := *cfg.Mobility
	p.Balance = []BalanceRule{{ID: "test", Enabled: enabled, RSSI: -65, PolicyTarget: PolicyTarget{APs: []string{ap}}}}
	cfg.Mobility = &p
	return cfg
}

func TestEarlyMasterControlsMatchOriginalPacketGroups(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-early-master-controls-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	type element struct {
		Type  int    `json:"type"`
		Value string `json:"value"`
	}
	var evidence struct {
		Rows []struct {
			Kind               string
			Enabled, Recipient bool
			SubmissionFailed   bool `json:"submission_failed"`
			Packets            [][]element
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 16 {
		t.Fatal("missing native wrapper/sender evidence", err)
	}
	for _, row := range evidence.Rows {
		if !row.Recipient || row.SubmissionFailed {
			continue
		}
		t.Run(fmt.Sprintf("%s/%t", row.Kind, row.Enabled), func(t *testing.T) {
			m, _, f, ap, cfg := sendTimingFixture(t)
			ap.GeneralCapabilities[0] |= 1 << 3
			cfg = earlyMasterPolicy(cfg, ap.ID, row.Enabled)
			m.mu.Lock()
			m.known[ap.ID], m.config = ap, cfg
			m.mu.Unlock()
			if row.Kind == "balance" {
				m.applyBalance(context.Background(), ap, cfg)
			} else {
				m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
			}
			checksumReceiptBarrier(t, m, ap)
			f.mu.Lock()
			var packets [][]element
			for _, packet := range f.packets {
				var elements []element
				for _, el := range packet.Elements {
					if el.Type != 0x25 || len(el.Value) < 10 {
						continue
					}
					typ := int(capwap.Uint16BE(el.Value[6:8]))
					if typ == 0x26 || typ == 0x3e || typ == 0x3a {
						elements = append(elements, element{typ, hex.EncodeToString(el.Value[10:])})
					}
				}
				if len(elements) > 0 {
					packets = append(packets, elements)
				}
			}
			f.mu.Unlock()
			if !reflect.DeepEqual(packets, row.Packets) {
				t.Fatal("packet grouping/value differs from native sender", packets, row.Packets)
			}
		})
	}
}

func TestEarlyMasterControlsDoNotAwaitACKOrRetryRejectedCallbacks(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities[0] |= 1 << 3
	cfg = earlyMasterPolicy(cfg, ap.ID, true)
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0x26, 1
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
		m.applyBalance(context.Background(), ap, cfg)
		m.applyReporting(context.Background(), ap, cfg)
		m.applyMobility(context.Background(), ap, cfg)
	}()
	first := waitMasterRFPacket(t, entered)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("earlier master callback waited for AP ACK")
	}
	m.mu.Lock()
	for _, kind := range []string{"band-navigation", "balance", "reporting", "roaming"} {
		if f := m.runtimeControls[ap.ID+"/"+kind]; f == nil || !f.Submitted {
			m.mu.Unlock()
			t.Fatal("tail not submitted before ACK", kind)
		}
	}
	m.mu.Unlock()
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	for _, kind := range []string{"band-navigation", "balance"} {
		key := ap.ID + "/" + kind
		state := m.status[key]
		if state.State != "rejected" {
			m.mu.Unlock()
			t.Fatal("lost AP rejection", kind, state)
		}
		state.At = time.Now().Add(-24 * time.Hour)
		m.status[key] = state
	}
	m.mu.Unlock()
	before := sendTimingEvents(f)
	m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
	m.applyBalance(context.Background(), ap, cfg)
	checksumReceiptBarrier(t, m, ap)
	if got := sendTimingEvents(f); !reflect.DeepEqual(before, got) {
		t.Fatal("poll revived a rejected native callback", before, got)
	}
	if want := []uint16{0x3a, 0x26, 0x3e, 0x55, 0x66, 0x57}; !reflect.DeepEqual(before, want) {
		t.Fatal("early callback or roaming order differs", before, want)
	}
}

func TestEarlyMasterNewMasterOwnsIdenticalReceipt(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities[0] |= 1 << 3
	cfg = earlyMasterPolicy(cfg, ap.ID, true)
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
	first := waitMasterRFPacket(t, entered)
	m.masterTimeSyncNeeded(ap)
	m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	state := m.status[ap.ID+"/band-navigation"]
	m.mu.Unlock()
	if state.State != "acknowledged" || state.EffectiveEnabled == nil || !*state.EffectiveEnabled {
		t.Fatal("old receipt overwrote new master or lost metadata", state)
	}
	if got := sendTimingEvents(f); !reflect.DeepEqual(got, []uint16{0x3a, 0x3a}) {
		t.Fatal("new master did not replay once", got)
	}
}

func TestEarlyMasterSubmissionFailureConsumesAttempt(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities[0] |= 1 << 3
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
	cfg = earlyMasterPolicy(cfg, ap.ID, true)
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
	m.applyBalance(context.Background(), ap, cfg)
	m.mu.Lock()
	band, balance := m.runtimeControls[ap.ID+"/band-navigation"], m.runtimeControls[ap.ID+"/balance"]
	m.mu.Unlock()
	m.applyBandNavigation(context.Background(), ap, cfg.BandNavigation)
	m.applyBalance(context.Background(), ap, cfg)
	m.mu.Lock()
	defer m.mu.Unlock()
	if band == nil || balance == nil || band.Submitted || balance.Submitted || m.runtimeControls[ap.ID+"/band-navigation"] != band || m.runtimeControls[ap.ID+"/balance"] != balance {
		t.Fatal("queue failure was not consumed exactly once")
	}
	if len(sendTimingEvents(f)) != 0 {
		t.Fatal("stale connection received early controls")
	}
}
