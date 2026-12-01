package admin

import (
	"encoding/binary"
	"testing"

	"uacgo/cweng"
)

func TestAdminWserviceOpenAndPSK(t *testing.T) {
	m := &Manager{config: Config{Services: []Service{
		{ID: "open", WLAN: 1, SSID: "open-net", Enabled: true, Security: "open", Radios: RadioList{1}},
		{ID: "psk", WLAN: 2, SSID: "psk-net", Enabled: true, Security: "wpa2-psk", Passphrase: "12345678", Radios: RadioList{1, 2}},
		{ID: "off", WLAN: 3, SSID: "off", Enabled: false, Security: "open", Radios: RadioList{1}},
		{ID: "ent", WLAN: 4, SSID: "ent", Enabled: true, Security: "wpa2-enterprise", Radios: RadioList{1}},
	}}}
	got := (adminWservice{m: m}).WlanServices(cweng.APStatus{})
	if len(got) != 3 {
		t.Fatalf("services = %d, want 3", len(got))
	}
	if got[0].Para.G != 0 || got[0].Para.D != 10000 || len(got[0].Tail) != 0 {
		t.Fatalf("open service = %+v", got[0])
	}
	if got[1].Para.G != 4 || len(got[1].Tail) != 16 {
		t.Fatalf("psk service = %+v", got[1])
	}
	if binary.BigEndian.Uint16(got[1].Tail[6:8]) != 8 || string(got[1].Tail[8:]) != "12345678" {
		t.Fatalf("psk tail = %x", got[1].Tail)
	}
	if got[2].RadioID != 2 {
		t.Fatalf("second psk radio = %d", got[2].RadioID)
	}
}
func TestAdminWserviceRadiosFromSnapshot(t *testing.T) {
	m, _ := testController(t)
	st := cweng.APStatus{
		ID: "3c:06:a7:95:93:a1",
		Capabilities: []cweng.RadioCapability{{
			RadioID: 2, Band: "5 GHz", SupportAC: true,
		}},
	}
	got := (adminWservice{m: m}).Radios(st)
	if len(got) != 1 || got[0].RadioID != 2 {
		t.Fatalf("radio configs = %+v", got)
	}
	if !got[0].HasAdv || len(got[0].Rate.AssembleValue()) != 55 {
		t.Fatalf("advanced/rate not built: %+v", got[0])
	}
}

func TestAdminWserviceFiltersByAPAndBinding(t *testing.T) {
	m := &Manager{config: Config{Services: []Service{{
		ID: "vlan20", WLAN: 5, SSID: "bound", Enabled: true, Security: "open",
		Radios: RadioList{1}, APs: []string{"aa:bb:cc:dd:ee:01"},
		Bindings: []ServiceBinding{{AP: "aa:bb:cc:dd:ee:01", Radio: 1, VLAN: 20}},
	}}}}
	svc := adminWservice{m: m}
	if got := svc.WlanServices(cweng.APStatus{ID: "aa:bb:cc:dd:ee:01"}); len(got) != 1 || got[0].Para.C != 20 {
		t.Fatalf("bound AP = %+v", got)
	}
	if got := svc.WlanServices(cweng.APStatus{ID: "aa:bb:cc:dd:ee:02"}); len(got) != 0 {
		t.Fatalf("unbound AP = %+v", got)
	}
}

func TestWserviceSecurityRejectsUnsupportedTypes(t *testing.T) {
	for _, sec := range []string{"wep", "wpa-enterprise", "wpa2-enterprise"} {
		if _, _, ok := wserviceSecurity(Service{Security: sec, Passphrase: "12345678"}, WirelessOptions{}); ok {
			t.Fatalf("unsupported security %q was accepted", sec)
		}
	}
}
