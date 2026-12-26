package admin

import (
	"encoding/binary"
	"fmt"
	"uacgo/capwap"
	"uacgo/cweng"
)

func privateSettingHeader(vendor uint32, field uint16, typ uint16, value []byte) capwap.Element {
	return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(vendor, field, []capwap.PrivElementValue{{Type: typ, Value: value}})}
}

func privateSetting(typ uint16, value []byte) capwap.Element {
	return privateSettingHeader(0x12345678, typ, typ, value)
}

// Official V4 roaming producers write the outer vendor/field pair as zero for
// private 0x55, 0x66/0xc0 and 0x57; only 0x9d keeps vendor 0x12345678 and
// field 0x9d. The private TLV type still carries the actual element id.
func privateZeroHeaderSetting(typ uint16, value []byte) capwap.Element {
	return privateSettingHeader(0, 0, typ, value)
}
func managementElements(o APOptions, ap cweng.APStatus) ([]capwap.Element, error) {
	return managementElementsForEdit(o, ap, false)
}

func managementElementsForEdit(o APOptions, ap cweng.APStatus, edit bool) ([]capwap.Element, error) {
	if err := validateAPOptions(o); err != nil {
		return nil, err
	}
	var out []capwap.Element

	if o.Mesh != nil {
		if !ap.HasCapability(44) {
			return nil, fmt.Errorf("AP 未声明 Mesh 能力")
		}
		b := []byte{0, 1, 0, 0x15, 0, 2, 0, boolean(*o.Mesh)}
		out = append(out, privateSetting(0x76, b))
	}
	if o.USB != nil {
		if !ap.HasCapability(100) {
			return nil, fmt.Errorf("AP 未声明 USB 管理能力")
		}
		out = append(out, privateSetting(0xd7, []byte{0, 1, 0, 2, 0, 1, boolean(*o.USB)}))
	}

	// V6 apmngr_pkt_config_update_request_pkt_send @0x6119c4:
	// CW Timers = discovery20/echo. Private05 is client keepalive/miss count,
	// not two independent heartbeat periods as the early prototype named it.
	if o.ClientKeepAlive != nil || o.EchoMisses != nil {
		keep, miss := uint32(30), uint32(5)
		if o.ClientKeepAlive != nil {
			keep = *o.ClientKeepAlive
		}
		if o.EchoMisses != nil {
			miss = *o.EchoMisses
		}
		value := binary.BigEndian.AppendUint32(nil, keep)
		value = binary.BigEndian.AppendUint32(value, miss)
		out = append(out, privateSetting(5, value))
	}
	if o.OfflineSelfManage != nil {
		words := capwap.PrivApOfflineMngr{Words: [6]uint32{uint32(boolean(*o.OfflineSelfManage)), 300, 0, 0, 0, 0}}
		out = append(out, privateSetting(0x3c, words.AssembleValue()))
	}
	if o.EchoSeconds != nil {
		out = append(out, capwap.Element{Type: 0xc, Value: []byte{20, *o.EchoSeconds}})
	}
	if o.ClientIdle != nil {
		out = append(out, capwap.Element{Type: 0x17, Value: binary.BigEndian.AppendUint32(nil, *o.ClientIdle)})
	}

	if len(o.Ports) > 0 {
		for _, p := range o.Ports {
			found := false
			for _, port := range ap.Ports {
				found = found || port.ID == p.ID && !port.Uplink
			}
			if len(ap.Ports) == 0 {
				found = int(p.ID) <= ap.ExtWirePhys
			}
			if !found {
				return nil, fmt.Errorf("AP 未声明可配置下联端口 %d", p.ID)
			}
			if p.VLAN != nil && !ap.SupportsPortVLAN(p.ID) {
				return nil, fmt.Errorf("AP 未声明端口 %d 的 VLAN 配置协议", p.ID)
			}
			if p.Enabled != nil && !ap.SupportsPortEnable() {
				return nil, fmt.Errorf("AP 未声明端口启停控制能力")
			}
		}
		vlan, enabled := []byte{}, []byte{}
		nv, ne := byte(0), byte(0)
		for _, p := range o.Ports {
			if p.VLAN != nil {
				vlan = append(vlan, p.ID)
				vlan = binary.BigEndian.AppendUint16(vlan, *p.VLAN)
				nv++
			}
			if p.Enabled != nil {
				enabled = append(enabled, p.ID, boolean(*p.Enabled))
				ne++
			}
		}
		if nv > 0 {
			if ap.UsesExtendedPortVLAN() {
				out = append(out, apExtraSetting(1, append([]byte{nv}, vlan...)))
			} else {
				// The legacy command replaces the complete LAN VLAN vector.
				// Unconfigured LANs use the original AC's default0 (no VLAN
				// assignment), rather than invented native/extended commands.
				var legacy capwap.PrivApWireVlan2
				for _, p := range o.Ports {
					if p.VLAN != nil {
						legacy.Vlans[p.ID-1] = *p.VLAN
					}
				}
				if ap.ExtWirePhys == 1 {
					out = append(out, privateSetting(0x30, capwap.PrivApWireVlan(legacy.Vlans[0]).AssembleValue()))
				} else {
					out = append(out, privateSetting(0x43, legacy.AssembleValue()))
				}
			}
		}
		if ne > 0 {
			out = append(out, apExtraSetting(16, append([]byte{ne}, enabled...)))
		}
	}
	if edit {
		// _apmngr_pkt_element_encap(flag=1) always includes the legacy
		// 64+64 account, independently of optional capability79/a9.
		var user capwap.PrivApUser
		legacy := APAccount{Username: "admin", Password: "xxxxxx"}
		if o.LegacyAccount != nil {
			legacy = *o.LegacyAccount
		}
		copy(user.Username[:63], legacy.Username)
		copy(user.Password[:63], legacy.Password)
		out = append(out, privateSetting(0x3d, user.AssembleValue()))
	}
	if o.Trunk != nil {
		if !ap.SupportTrunk {
			return nil, fmt.Errorf("AP 未声明 Trunk 能力")
		}
		out = append(out, privateSetting(0x44, binary.BigEndian.AppendUint32(nil, uint32(boolean(*o.Trunk)))))
	}
	if o.LEDWiFiSync != nil {
		if !ap.HasCapability(42) {
			return nil, fmt.Errorf("AP 未声明 LED 随无线状态同步能力")
		}
		mode := uint32(1)
		if *o.LEDWiFiSync {
			mode = 3
		}
		out = append(out, privateSetting(0x6f, binary.BigEndian.AppendUint32(nil, mode)))
	}
	if o.Bluetooth != nil && ap.HasCapability(77) {
		// Native byte occupies the high byte of its four-byte element.
		out = append(out, privateSetting(0xa7, []byte{boolean(*o.Bluetooth), 0, 0, 0}))
	}
	if o.Account != nil {
		if ap.HasCapability(79) {
			user := capwap.PrivApWebAccount{Algorithm: 1, Username: []byte(o.Account.Username), Password: capwap.APWebPasswordV2(o.Account.Password)}
			out = append(out, privateSetting(0xa9, user.AssembleValue()))
		}
	}

	if o.FitFatButton != nil {
		if !ap.HasCapability(73) {
			return nil, fmt.Errorf("AP 未声明 FIT/FAT 按键控制能力")
		}
		out = append(out, privateSetting(0xa4, binary.BigEndian.AppendUint32(nil, uint32(boolean(*o.FitFatButton)))))
	}
	if mode := o.RFMode; mode != nil {
		if !ap.HasCapability(92) {
			return nil, fmt.Errorf("AP 未声明整机射频模式切换能力")
		}
		found := false
		for _, v := range ap.RadioModes {
			found = found || v.ID == mode.ID
		}
		if mode.Enabled && !found {
			return nil, fmt.Errorf("AP 未声明所选射频模式")
		}
		out = append(out, privateSetting(0xbc, []byte{boolean(mode.Enabled), mode.ID, 0}))
	}

	if o.RegionCode != nil {
		out = append(out, privateSetting(0x98, []byte{*o.RegionCode}))
	}

	if o.LAG != nil {
		if !ap.HasCapability(71) {
			return nil, fmt.Errorf("AP 未声明链路聚合能力")
		}
		if len(ap.Ports) > 0 {
			for _, id := range o.LAG.Ports {
				found := false
				for _, port := range ap.Ports {
					found = found || port.ID == id && port.LAG
				}
				if !found {
					return nil, fmt.Errorf("端口 %d 未声明链路聚合能力", id)
				}
			}
		}
		// apmngr_lag_config_edit parses the stored comma-separated text into
		// byte port IDs before the sender serializes count bytes. Only an
		// empty list uses the sender's literal "0" fallback.
		ports := []byte("0")
		if len(o.LAG.Ports) > 0 {
			ports = append([]byte{}, o.LAG.Ports...)
		}
		value := []byte{boolean(o.LAG.Enabled), o.LAG.Mode, byte(len(ports))}
		value = append(value, ports...)
		out = append(out, privateSetting(0xa3, value))
	}
	return out, nil
}
func apExtraSetting(kind uint16, value []byte) capwap.Element {
	b := binary.BigEndian.AppendUint16(nil, 1)
	b = binary.BigEndian.AppendUint16(b, kind)
	b = binary.BigEndian.AppendUint16(b, uint16(len(value)))
	b = append(b, value...)
	return privateSetting(0xc8, b)
}
