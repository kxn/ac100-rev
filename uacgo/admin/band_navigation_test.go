package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"testing"
	"uacgo/cweng"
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

func TestReconcileAPBandNavigationOrderRespectsAPWSSGuard(t *testing.T) {
	for _, tc := range []struct {
		name      string
		nav       BandNavigation
		wantWire  []byte
		wantAfter bool
	}{
		{
			name:      "enabled",
			nav:       BandNavigation{Enabled: true, Threshold5G: 20, Difference: 4, MaxFailures: 10},
			wantWire:  []byte{1, 20, 4, 10},
			wantAfter: false,
		},
		{
			name:      "disabled",
			nav:       BandNavigation{Enabled: false, Threshold5G: 30, Difference: 4, MaxFailures: 10},
			wantWire:  []byte{0, 30, 4, 10},
			wantAfter: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, e := testController(t)
			f, ap := newDeferredAP(t, e)
			ap.GeneralCapabilities = []uint32{1 << 3}
			ap.Radios = 2
			ap.Capabilities = []cweng.RadioCapability{{RadioID: 2, Band: "5 GHz", MaxSSID: 8}}
			nav := tc.nav
			cfg := Config{
				BandNavigation: &nav,
				Services: []Service{{
					ID:       "svc",
					SSID:     "Corp",
					Security: "open",
					Enabled:  true,
					Radios:   []uint8{2},
					WLAN:     1,
				}},
			}
			m.mu.Lock()
			m.known[ap.ID] = ap
			m.config = cfg
			m.mu.Unlock()

			m.reconcileAP(cweng.PinAP(context.Background(), ap), ap, cfg)
			checksumReceiptBarrier(t, m, ap)

			f.mu.Lock()
			navIdx, addIdx := -1, -1
			var gotWire []byte
			for i, p := range f.packets {
				for _, el := range p.Elements {
					if el.Type == 0x25 && len(el.Value) >= 10 && binary.BigEndian.Uint16(el.Value[6:]) == 0x3a {
						navIdx = i
						gotWire = append([]byte(nil), el.Value[10:]...)
					}
					if el.Type == 0x400 && addIdx == -1 {
						addIdx = i
					}
				}
			}
			f.mu.Unlock()

			if navIdx == -1 || addIdx == -1 {
				t.Fatalf("missing expected packets: navIdx=%d addIdx=%d", navIdx, addIdx)
			}
			if !bytes.Equal(gotWire, tc.wantWire) {
				t.Fatalf("0x3a payload = %x, want %x", gotWire, tc.wantWire)
			}
			if tc.wantAfter && navIdx <= addIdx {
				t.Fatalf("disabled 0x3a sent before ADD_WLAN: navIdx=%d addIdx=%d", navIdx, addIdx)
			}
			if !tc.wantAfter && navIdx >= addIdx {
				t.Fatalf("enabled 0x3a not sent before ADD_WLAN: navIdx=%d addIdx=%d", navIdx, addIdx)
			}

			m.mu.Lock()
			st := m.status[ap.ID+"/band-navigation"]
			m.mu.Unlock()
			if st.EffectiveEnabled == nil || *st.EffectiveEnabled != tc.nav.Enabled {
				t.Fatalf("unexpected band-navigation status: %+v", st)
			}
		})
	}
}
