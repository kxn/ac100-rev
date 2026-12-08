package admin

import "uacgo/cweng"

// V4 single/bulk RF editors and the RRM channel setter map HDAP channels
// 2..13 except11 to the native -1/auto sentinel. This is an edit operation,
// not a normalization pass over restored database state or master replay.
func hdapEditedChannel(ap cweng.APStatus, channel int) int {
	if ap.HDAPModel && channel >= 2 && channel <= 13 && channel != 11 {
		return 0
	}
	return channel
}

// rdmngr_db_do_relativity@61b9ec copies this narrow subset during RF
// inheritance. Power, enable, timing, ShortGI, EDCA and admission remain
// properties of the destination. It is not the same-AP RRST strategy.
func hdapRelatedRadio(source, peer RadioSetting) RadioSetting {
	peer = cloneRadio(peer)
	channel := nativeRFChannel(source)
	switch {
	case channel == -1:
	case channel == 1:
		channel = 11
	case channel == 11:
		channel = 1
	case channel >= 2 && channel <= 13:
		channel = -1
	case channel == 149:
		channel = 161
	default:
		channel = 149
	}
	nativeChannel := channel
	if channel == -1 {
		channel = 0
	}
	peer.Channel = &channel
	setNativeRFChannel(&peer, nativeChannel)
	if source.Advanced == nil || peer.Advanced == nil {
		return peer
	}
	a, s := *peer.Advanced, source.Advanced
	a.Mode, a.Bandwidth, a.MaxClients = s.Mode, s.Bandwidth, s.MaxClients
	a.WMM, a.BroadcastProbe = s.WMM, s.BroadcastProbe
	a.RSSIRestrict, a.RSSIThreshold = s.RSSIRestrict, s.RSSIThreshold
	a.RSSIKick, a.RSSIKickThreshold = s.RSSIKick, s.RSSIKickThreshold
	if s.DCS != nil || a.DCS != nil {
		dcs := DCSConfig{Interval: 8, Occupancy: 50, Tolerance: 20}
		if s.DCS != nil {
			dcs = *s.DCS
		}
		a.DCS = &dcs
	}
	peer.Advanced, peer.Bandwidth = &a, nil
	return peer
}

func relateHDAPInheritedRadio(cfg *Config, target cweng.APStatus, source RadioSetting, inventory map[string]cweng.APStatus) error {
	if !target.HDAPModel || target.HDAPPeerID == nil {
		return nil
	}
	for _, peer := range inventory {
		if peer.EntryID != *target.HDAPPeerID || peer.ID == target.ID {
			continue
		}
		for _, row := range effectiveRadioConfigBase(*cfg, peer).Radios {
			if row.AP != peer.ID || row.Radio != source.Radio {
				continue
			}
			row = hdapRelatedRadio(source, row)
			for _, cap := range peer.Capabilities {
				if cap.RadioID == row.Radio {
					if err := validateAdvanced(row, peer, cap); err != nil {
						return err
					}
				}
			}
			putLinkedRadio(cfg, row)
			break
		}
		break
	}
	return nil
}

// Both template inheritance callbacks run in native low/high MAC order.
// Each copies its parent RF row before relating the peer; the second copy
// must not accidentally inherit a peer result produced by the first one.
func planHDAPCreationRadios(cfg *Config, entries []*cweng.APEntry, inherited map[string]bool) error {
	initial := *cfg
	initial.Radios = append([]RadioSetting{}, cfg.Radios...)
	inventory := map[string]cweng.APStatus{}
	for _, entry := range entries {
		ap, err := radioFrequencyAP(*cfg, entry.OfflineStatus())
		if err != nil {
			return err
		}
		inventory[entry.MAC] = ap
	}
	for _, entry := range entries {
		if !inherited[entry.MAC] {
			continue
		}
		ap := inventory[entry.MAC]
		for _, source := range effectiveRadioConfigBase(initial, ap).Radios {
			if source.AP != ap.ID {
				continue
			}
			putLinkedRadio(cfg, source)
			if err := relateHDAPInheritedRadio(cfg, ap, source, inventory); err != nil {
				return err
			}
		}
	}
	return nil
}
