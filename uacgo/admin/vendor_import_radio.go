package admin

import "fmt"

// convertVendorRadio follows the SQLite RF row callback. Native AX text-null
// sentinels retain their native bytes for the separate Join/master phases.
func convertVendorRadio(r vendorRow, ap string) (RadioSetting, error) {
	// The native SQLite callback rejects SQL NULL even for columns whose
	// values it otherwise ignores. Text "null" is a distinct AX sentinel.
	for key, isNull := range r.nulls {
		if isNull {
			return RadioSetting{}, fmt.Errorf("NULL radio column %s cannot be restored by the native callback", key)
		}
	}
	on := func(key string) bool { return r.s(key) == "on" }
	enabled, channel, level := on("rf_state"), r.n("channel"), r.n("power_level")
	// SQLite stores the native signed16 automatic-channel sentinel. Go's
	// public/configuration representation uses0 for automatic selection.
	if channel == -1 || channel == 65535 {
		channel = 0
	}
	setting := RadioSetting{AP: ap, Radio: uint8(r.n("rf_id") & 15), Enabled: &enabled, Channel: &channel, PowerLevel: &level}
	a := RadioAdvanced{Mode: r.n("mode"), Bandwidth: r.n("bandwidth"), MaxClients: r.n("max_usr"), Antenna: r.n("antenna"), Fragmentation: r.n("frag_thr"), RTS: r.n("rts_thr"), Beacon: r.n("bcn_intvl"), DTIM: r.n("dtim_prd"), ManagementRate: r.n("manage_frame_rate"), RSSIThreshold: r.n("rssi_restrict_val"), RSSIKickThreshold: r.n("rssi_kick_val"), GI: r.n("gi_mode")}
	for key, dst := range map[string]*bool{"wmm": &a.WMM, "short_gi": &a.ShortGI, "brd_probe": &a.BroadcastProbe, "rssi_restrict": &a.RSSIRestrict, "rssi_kick": &a.RSSIKick, "airtime": &a.Airtime, "downlink_mumimo": &a.DownlinkMUMIMO, "uplink_mumimo": &a.UplinkMUMIMO, "downlink_ofdma": &a.DownlinkOFDMA, "uplink_ofdma": &a.UplinkOFDMA, "twt": &a.TWT, "enable_6g": &a.Enable6G, "enable_6g_psc": &a.PSC6G} {
		*dst = on(key)
	}
	a.DCS = &DCSConfig{Mode: r.n("rf_chnl_dcs"), Online: on("rf_online_switch"), Interval: r.n("rf_check_circle"), Occupancy: r.n("rf_chnl_occup_threshold"), Tolerance: r.n("rf_chnl_tolerance")}
	a.Reject = &AdmissionControl{Enabled: on("reject_enable"), Threshold: r.n("reject_limit"), Difference: r.n("reject_diff")}
	frequency := r.n("freq_band")
	if r.has("freq_band") {
		if frequency < 0 || frequency > 1 {
			return RadioSetting{}, fmt.Errorf("unsupported physical frequency %d for radio %d", frequency, r.n("rf_id"))
		}
		setting.Frequency = &frequency
	}
	raw := nativeRadioAXBytes(a)
	unset := false
	for i, key := range [...]string{"downlink_mumimo", "uplink_mumimo", "downlink_ofdma", "uplink_ofdma", "twt", "gi_mode", "enable_6g", "enable_6g_psc"} {
		if key != "gi_mode" && r.data[key] == "null" {
			raw[i], unset = 255, true
		}
	}
	if unset {
		a = withNativeRadioAXBytes(a, raw)
	}
	// rf_chnl_reselect and chErrFrameRatio are recognized but not restored
	// by rdmngr_db_sqlite_cb; never replay a saved one-shot reselect bit.
	r.s("rf_chnl_reselect")
	setting.Advanced = &a
	var err error
	setting.NativeRF, err = vendorRFState(setting, r.n("channel"))
	if err != nil {
		return RadioSetting{}, err
	}
	return setting, nil
}
