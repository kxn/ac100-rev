package admin

import (
	"uacgo/cweng"
)

func linkedAPFixture() cweng.APStatus {
	c := cweng.RadioCapability{Band: "5 GHz", MaxClients: 128, Modes: []int{7, 9}, Bandwidths: []int{0, 2, 3}, Channels: []int{36, 40, 44, 48}}
	a, b := c, c
	a.RadioID = 1
	b.RadioID = 3
	return cweng.APStatus{ID: "ap", Capabilities: []cweng.RadioCapability{a, b}, RadioLinkage: &cweng.RadioLinkage{TableID: 1, DefaultBandwidths: cweng.NumberList{0, 0, 0}, DefaultChannels: cweng.NumberList{36, 36, 36}, Rows: []cweng.RadioLinkageRow{{TableMask: 3, FeatureMask: 1, Regions: []int{0}, Radios: []cweng.RadioLinkageMember{{Radio: 1, StatusMask: 3, Bandwidths: []int{0}, Channels: []int{36, 40}, EqualChannel: true}, {Radio: 3, StatusMask: 3, Bandwidths: []int{0}, Channels: []int{36, 40}, EqualChannel: true}}}}}}
}
func linkedConfig(ap cweng.APStatus, ch1, ch3 int) Config {
	a := defaultRadioAdvanced(ap.Capabilities[0])
	a.Bandwidth = 0
	return Config{Radios: []RadioSetting{{AP: ap.ID, Radio: 1, Channel: &ch1, Advanced: &a}, {AP: ap.ID, Radio: 3, Channel: &ch3, Advanced: &a}}}
}
