package admin

import (
	"context"
	"testing"
	"time"
)

func TestMasterTimeSyncQueuesOnceAndRepeatsOnMasterResync(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{0, 1 << 17}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	count := func() int {
		t.Helper()
		// A queued barrier waits for all preceding CAPWAP ACKs; the clock
		// command does not request or wait for an independent TDCP result.
		if _, err := e.Request(ctx, ap.ID, 7, nil); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, p := range f.packets {
			for _, el := range p.Elements {
				if raw, ok := privateEnvelopeValue(el.Value, 0x83); el.Type == 0x25 && ok {
					if len(raw) < 9 || raw[8] != 0 {
						t.Fatal("clock requested JSON reply")
					}
					n++
				}
			}
		}
		return n
	}
	m.applyMasterTimeSync(ctx, ap)
	m.applyMasterTimeSync(ctx, ap)
	if n := count(); n != 1 {
		t.Fatal("reconcile tick duplicated master clock command", n)
	}
	m.resyncConfiguration(ap)
	m.applyMasterTimeSync(ctx, ap)
	if n := count(); n != 2 {
		t.Fatal("master resync omitted clock callback", n)
	}
	m.mu.Lock()
	m.applied[ap.ID+"/radio:1"] = "stable"
	m.applied[ap.ID+"/ap-settings"] = "previous-master"
	m.mu.Unlock()
	m.masterTimeSyncNeeded(ap) // matching checksum still invokes master callbacks
	m.applyMasterTimeSync(ctx, ap)
	if n := count(); n != 3 {
		t.Fatal("matching-checksum master omitted clock callback", n)
	}
	m.mu.Lock()
	radio := m.applied[ap.ID+"/radio:1"]
	management := m.applied[ap.ID+"/ap-settings"]
	m.mu.Unlock()
	if radio != "stable" {
		t.Fatal("clock callback invalidated unchanged RF configuration")
	}
	if management != "" {
		t.Fatal("matching-checksum master skipped unconditional AP management callback")
	}
	ap.GeneralCapabilities = nil
	m.applyMasterTimeSync(ctx, ap)
	if n := count(); n != 3 {
		t.Fatal("clock sent without capability49", n)
	}
}
