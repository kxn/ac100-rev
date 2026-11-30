package admin

import (
	"bytes"
	"testing"
)

func TestV4WLANEntriesUseConfiguredSSIDs(t *testing.T) {
	m := &Manager{config: Config{Services: []Service{
		{Enabled: true, SSID: "kxn5g", Radios: RadioList{1, 2}},
		{Enabled: false, SSID: "disabled", Radios: RadioList{1}},
		{Enabled: true, SSID: "guest", Radios: RadioList{2}},
	}}}
	got := m.V4WLANEntries()
	if len(got) != 3 {
		t.Fatalf("entries = %d, want 3", len(got))
	}
	wantRadio := []uint8{1, 2, 2}
	wantSSID := []string{"kxn5g", "kxn5g", "guest"}
	for i := range got {
		if got[i].RadioID != wantRadio[i] || string(got[i].SSID) != wantSSID[i]+string(make([]byte, 32-len(wantSSID[i]))) {
			t.Fatalf("entry %d = radio %d ssid %q", i, got[i].RadioID, got[i].SSID)
		}
	}
}

func TestV4WLANEntriesUseConfiguredGBKEncoding(t *testing.T) {
	m := &Manager{config: Config{Services: []Service{{Enabled: true, SSID: "中文", Radios: []uint8{1},
		Options: &WirelessOptions{Encoding: "gbk"}}}}}
	got := m.V4WLANEntries()
	if len(got) != 1 || !bytes.Equal(got[0].SSID[:4], []byte{0xd6, 0xd0, 0xce, 0xc4}) {
		t.Fatalf("GBK SSID not used: %x", got)
	}
}
