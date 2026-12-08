package admin

import (
	"fmt"
	"strings"
)

// convertVendorService follows _wserv_for_each_cb's field-specific parsing.
// The supported flag retains the product's existing security-type boundary.
func convertVendorService(r vendorRow) (service Service, supported bool, err error) {
	for key, isNull := range r.nulls {
		if isNull {
			return Service{}, false, fmt.Errorf("NULL WLAN column %s cannot be restored by the native callback", key)
		}
	}
	textOn := func(key string) bool { return r.s(key) == "on" }
	intOn := func(key string) bool { return r.n(key) == 1 }
	encryption := r.n("encryption")
	security := "open"
	switch encryption {
	case 0:
	case 1:
		switch r.n("auth") {
		case 1:
			security = "wpa-psk"
		case 2:
			security = "wpa2-psk"
		case 3:
			security = "wpa-wpa2-psk"
		default:
			return Service{}, false, fmt.Errorf("unsupported PSK auth")
		}
	case 4:
		security = "wpa2-wpa3-psk"
	default:
		return Service{}, false, nil
	}
	s := Service{ID: importID("service", r.n("serv_id")), SSID: r.s("ssid"), Enabled: textOn("enable"), Hidden: !intOn("ssidbrd"), Security: security, Passphrase: r.s("key"), Radios: RadioList{1, 2}}
	nasID := r.s("ssid_id")
	if end := strings.IndexByte(nasID, 0); end >= 0 {
		nasID = nasID[:end]
	}
	// The SQL row callback reserves the last byte for its NUL terminator.
	if len(nasID) > 127 {
		nasID = nasID[:127]
	}
	o := WirelessOptions{NASID: nasID, Description: r.s("desc"), Encoding: "utf-8", Isolate: intOn("isolate"), VLAN: r.n("default_bind_vlan"), Auth: r.n("auth"), Cipher: r.n("cipher"), KeyUpdate: r.n("key_update_intv"), MLO: intOn("mlo_switch")}
	if r.n("ssid_code_type") == 0 {
		o.Encoding = "gbk"
	}
	mode := "client"
	if r.n("bw_ctrl_mode") == 0 {
		mode = "ssid"
	}
	o.RateLimit = &WirelessRateLimit{Enabled: byte(r.n("bw_ctrl_enable")) == 1, Mode: mode, Upload: r.n("up_limit") * 8, Download: r.n("down_limit") * 8}
	// The SQL callback stores each of these in a ushort but explicitly
	// masks the parsed value to8 bits. This is a restore operation; live
	// JCS writes use the full ushort and must not share this truncation.
	byteInShort := func(key string) int { return r.n(key) & 255 }
	o.Multicast = &MulticastOptions{ConfigureGlobal: true, GlobalSnooping: textOn("igmp_snooping_enable"), Snooping: textOn("igmp_snooping_switch"), Query: textOn("igmp_query_switch"), DropUnknown: byte(r.n("igmp_drop_unknown")) == 1, Rate2G: byteInShort("igmp_2g_rate"), Rate5G: byteInShort("igmp_5g_rate"), RateType2G: r.n("igmp_2g_rate_type"), RateType5G: r.n("igmp_5g_rate_type"), QueryInterval: byteInShort("igmp_query_interval"), MaxResponse: int(uint8(r.n("igmp_max_resp_time")))}
	mask := uint16(r.n("default_bind_freq"))
	if textOn("auto_bind") {
		s.AutoBindFrequencies = &mask
	}
	s.Options = &o
	s.NativeWLAN, err = vendorWLANState(s, r)
	if err != nil {
		return Service{}, false, err
	}
	return s, true, nil
}
