package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestBandNavigationUsesCAPWAPIndependentlyOfNativeModel(t *testing.T) {
	m, f, ap := nativeModelAP(t, func(json.RawMessage) json.RawMessage { t.Error("band navigation invoked native model"); return nil })
	m.applyBandNavigation(context.Background(), ap, &BandNavigation{Enabled: true, Threshold5G: 20, Difference: 4, MaxFailures: 10})
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	got := m.status[ap.ID+"/band-navigation"]
	m.mu.Unlock()
	if got.State != "acknowledged" {
		t.Fatal(got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.packets) != 2 || f.packets[0].Elements[0].Value[7] != 0x3a {
		t.Fatal("not the original private3a request", f.packets)
	}
}

func TestBandNavigationIsSeparateFromRSSIOrientation(t *testing.T) {
	b := BandNavigation{Enabled: true, Threshold5G: 20, Difference: 4, MaxFailures: 10}
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	e := b.element()
	if e.Value[7] != 0x3a || !bytes.Equal(e.Value[10:], []byte{1, 20, 4, 10}) {
		t.Fatalf("band navigation wire %x", e.Value)
	}
	b.Threshold5G = 1
	if b.validate() == nil {
		t.Fatal("invalid threshold")
	}
}
func TestBandNavigationReadbackRequiresActualModel(t *testing.T) {
	if _, err := bandModel([]byte(`{"error_code":0}`)); err == nil {
		t.Fatal("accepted missing model")
	}
	v, e := bandModel([]byte(`{"error_code":0,"apmng_band_navigation":{"settings":{"enable":"on","5g_threshold":"20"}}}`))
	if e != nil || v["enable"] != "on" {
		t.Fatal(v, e)
	}
}
