package admin

import (
	"math"
	"sort"
	"uacgo/cweng"
	"uacgo/mobility"
)

// Mesh RF callbacks select by frequency ordinal, not by assuming that every
// AP has the same number of radios. The last CAP radio covers the remaining
// RE radios in that band (_mesh_cb_child_rd_op@4bca58).
func meshParentRadio(child cweng.RadioCapability, parent, peer cweng.APStatus) uint8 {
	var p, c []cweng.RadioCapability
	for _, r := range parent.Capabilities {
		if r.Band == child.Band {
			p = append(p, r)
		}
	}
	for _, r := range peer.Capabilities {
		if r.Band == child.Band {
			c = append(c, r)
		}
	}
	sort.Slice(p, func(i, j int) bool { return p[i].RadioID < p[j].RadioID })
	sort.Slice(c, func(i, j int) bool { return c[i].RadioID < c[j].RadioID })
	for i, r := range c {
		if r.RadioID == child.RadioID && len(p) > 0 {
			return p[min(i, len(p)-1)].RadioID
		}
	}
	return 0
}
func meshRootForRadio(cfg Config, ap cweng.APStatus) (cweng.APStatus, bool) {
	if ap.MeshOrphan {
		return cweng.APStatus{}, false
	}
	seen := map[string]bool{ap.ID: true}
	id := ap.MeshParent
	for id != "" {
		if seen[id] {
			return cweng.APStatus{}, false
		}
		seen[id] = true
		p, ok := cfg.meshInventory[id]
		if !ok || p.MeshOrphan {
			return cweng.APStatus{}, false
		}
		if p.MeshParent == "" {
			return p, true
		}
		id = p.MeshParent
	}
	return cweng.APStatus{}, false
}

// mesh_set_rd_cfg_to_re_handle@4bea34 + mesh_set_rd_cfg_to_re@4bde50.
// This materializes the same child RD database view from the CAP snapshot;
// normal reconciliation then queues the child's configuration/commit.
func meshRadioConfig(cfg Config, ap cweng.APStatus) Config {
	if meshRadioDetached(cfg, ap) {
		return cfg
	}
	// The enable listener uses the direct AP-manager CAP, independently of
	// the RF field-copy path. A missing same-band source defaults to ON.
	direct, directKnown := cfg.meshInventory[ap.MeshParent]
	sourceEnable := map[uint8]bool{}
	if ap.MeshParent != "" && !ap.MeshOrphan {
		if directKnown {
			var source Config
			if _, valid := meshRootForRadio(cfg, ap); valid && direct.ID != ap.ID {
				source = effectiveRadioConfig(cfg, direct)
			} else {
				source = effectiveRadioConfigBase(cfg, direct)
			}
			for _, r := range source.Radios {
				if r.AP == direct.ID && r.Enabled != nil {
					sourceEnable[r.Radio] = *r.Enabled
				}
			}
		}
		enables := capRadioStates(ap, direct, sourceEnable)
		cfg.Radios = append([]RadioSetting(nil), cfg.Radios...)
		for i, r := range cfg.Radios {
			if r.AP == ap.ID {
				if on, found := enables[r.Radio]; found {
					r.Enabled = &on
					cfg.Radios[i] = r
				}
			}
		}
	}
	parent, ok := meshRootForRadio(cfg, ap)
	if !ok {
		return cfg
	}
	source := effectiveRadioConfig(cfg, parent)
	byID := map[uint8]RadioSetting{}
	for _, r := range source.Radios {
		if r.AP == parent.ID {
			byID[r.Radio] = r
		}
	}
	caps := map[uint8]cweng.RadioCapability{}
	for _, c := range ap.Capabilities {
		caps[c.RadioID] = c
	}
	mode := meshBackhaulMode(cfg.Mesh)
	cfg.Radios = append([]RadioSetting(nil), cfg.Radios...)
	for i, r := range cfg.Radios {
		if r.AP != ap.ID {
			continue
		}
		c, ok := caps[r.Radio]
		if !ok {
			continue
		}
		r = cloneRadio(r)
		// V4 handles frequency0/1 only. A newer AP's other bands retain
		// their independent RF state rather than copying a 5 GHz slot.
		if c.Band != "2.4 GHz" && c.Band != "5 GHz" {
			continue
		}
		sourceID := r.Radio
		copyRF := mode == 2
		if c.Band == "5 GHz" {
			copyRF = len(ap.Capabilities) == 2 || len(parent.Capabilities) == 3 && r.Radio == 2 || mode == 2
			if len(parent.Capabilities) == 2 && len(ap.Capabilities) == 3 {
				sourceID = 2
				p := byID[2]
				ch := 0
				if p.Channel != nil {
					ch = *p.Channel
				}
				copyRF = ch == 0 || mobility.V4ChannelBand(ch) == int(r.Radio)
				if !copyRF && actualMobilityMode(cfg) != 1 {
					fallback := 36
					if r.Radio == 3 {
						fallback = 149
						region := linkageRegion(cfg, ap)
						if ap.RadioLinkage != nil && region >= 1 && region <= 3 {
							fallback = 100
						}
					}
					r.Channel = &fallback
					setNativeRFChannel(&r, fallback)
				}
			}
		}
		p, ok := byID[sourceID]
		if !ok || p.Advanced == nil || r.Advanced == nil {
			cfg.Radios[i] = r
			continue
		}
		a := *r.Advanced
		a.MaxClients = min(p.Advanced.MaxClients, c.MaxClients)
		if copyRF {
			a.Mode = p.Advanced.Mode
			if c.Band == "5 GHz" {
				if a.Mode == 13 && !c.SupportBE {
					a.Mode = 11
				}
				if a.Mode == 11 && !c.SupportAX {
					a.Mode = 9
				}
				if a.Mode == 9 && !c.SupportAC {
					a.Mode = 7
				}
			} else {
				if a.Mode == 12 && !c.SupportBE {
					a.Mode = 10
				}
				if a.Mode == 10 && !c.SupportAX {
					a.Mode = 6
				}
			}
			a.Bandwidth = p.Advanced.Bandwidth
			if a.Bandwidth == 6 && !c.Support240 || a.Bandwidth == 5 && !c.Support160 {
				a.Bandwidth = 2
			}
			if p.Channel != nil {
				ch := *p.Channel
				if ch != 0 && !hasInt(c.Channels, ch) {
					ch = 0
				}
				r.Channel = &ch
				if ch == *p.Channel {
					copyNativeRFChannel(&r, p)
				} else {
					setNativeRFChannel(&r, -1)
				}
			}
			if p.PowerLevel != nil {
				level := *p.PowerLevel
				r.PowerLevel = &level
				power := levelPower(level, c)
				r.Power = &power
			} else if p.Power != nil {
				// Standalone absolute-dBm overrides still enter the original
				// Mesh callback as a CAP power level, then use the RE's range.
				for _, pc := range parent.Capabilities {
					if pc.RadioID != sourceID || pc.MaxPower <= pc.MinPower {
						continue
					}
					level := max(1, min(10, 1+int(math.Round(float64(*p.Power-pc.MinPower)*9/float64(pc.MaxPower-pc.MinPower)))))
					r.PowerLevel = &level
					power := levelPower(level, c)
					r.Power = &power
				}
			}
		}
		r.Advanced = &a
		cfg.Radios[i] = r
	}
	return cfg
}
