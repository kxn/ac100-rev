package admin

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"uacgo/cweng"
)

func templateFrequencyInputs(t APTemplate) map[uint8]int {
	out := map[uint8]int{}
	for _, r := range t.Options.Radios {
		if r.Frequency != nil {
			out[r.Radio] = *r.Frequency
		}
	}
	return out
}

// Native model templates own logical RF/WLAN rows (role0). Their frequency
// edit invokes the same listener, without changing already-created AP copies.
// A legacy Go template with no WLAN DB has no stored binding row to replay.
func (m *Manager) templateFrequencyWLANsLocked(cfg Config, old APTemplate, next *APTemplate) error {
	if reflect.DeepEqual(templateFrequencyInputs(old), templateFrequencyInputs(*next)) {
		return nil
	}
	before, ok := templateRefreshAP(old, m.known)
	if !ok {
		return fmt.Errorf("模板型号的原射频能力尚未可用")
	}
	after, ok := templateRefreshAP(*next, m.known)
	if !ok {
		return fmt.Errorf("模板型号未提供所选频段的射频能力")
	}
	// The inventory sample supplies only the model facts, not its Mesh role.
	before.MeshDevice, before.Encapsulated, before.MeshParent, before.ProductType = false, false, "", 0
	after.MeshDevice, after.Encapsulated, after.MeshParent, after.ProductType = false, false, "", 0
	next.Options = cloneOptions(next.Options)
	for i, request := range next.Options.Radios {
		var previous RadioSetting
		var prior, selected cweng.RadioCapability
		for _, c := range before.Capabilities {
			if c.RadioID == request.Radio {
				prior = c
				previous = defaultAPRadio(before, c)
			}
		}
		for _, r := range old.Options.Radios {
			if r.Radio == request.Radio {
				previous = mergeRadio(previous, r)
			}
		}
		for _, c := range after.Capabilities {
			if c.RadioID == request.Radio {
				selected = c
			}
		}
		if prior.Band == selected.Band {
			continue
		}
		if request.Enabled != nil && !*request.Enabled {
			// The native OFF branch only changes enable, even for templates.
			previous.Enabled = clonePtr(request.Enabled)
			band := radioBandCode(prior.Band)
			previous.Frequency, previous.AP = &band, ""
			next.Options.Radios[i] = previous
			continue
		}
		enabled := previous.Enabled == nil || *previous.Enabled
		r := mergeRadio(modelResetRadio(after, selected, enabled, previous), request)
		r.AP = ""
		if err := validateKnownRadio(r, after); err != nil {
			return err
		}
		next.Options.Radios[i] = r
	}
	after, ok = templateRefreshAP(*next, m.known)
	if !ok {
		return fmt.Errorf("模板频段能力调整失败")
	}
	after.MeshDevice, after.Encapsulated, after.MeshParent, after.ProductType = false, false, "", 0
	if next.WLANBindings == nil {
		return nil
	}
	work := cfg
	work.Services = slices.Clone(cfg.Services)
	for i := range work.Services {
		s := &work.Services[i]
		rows := []ServiceRadioBinding{}
		for _, r := range next.WLANBindings {
			if r.Service == s.ID {
				rows = append(rows, ServiceRadioBinding{r.Radio, r.WLAN, r.VLAN})
			}
		}
		s.APs, s.Groups = nil, nil
		s.APBindings = []ServiceAPBinding{{next.ID, rows}}
	}
	radios := slices.Clone(after.Capabilities)
	sort.Slice(radios, func(i, j int) bool { return radios[i].RadioID < radios[j].RadioID })
	changed := false
	for _, c := range radios {
		for _, prior := range before.Capabilities {
			if c.RadioID == prior.RadioID && c.Band != prior.Band {
				step, ok := before.WithRadioBand(c.RadioID, c.Band)
				if !ok {
					return fmt.Errorf("模板的中间频段能力不可用")
				}
				if err := m.frequencyWLANsLocked(&work, before, step, c.RadioID, nil); err != nil {
					return err
				}
				before = step
				changed = true
				break
			}
		}
	}
	if !changed {
		return nil
	}
	rows := []TemplateWLANBinding{}
	for _, s := range work.Services {
		if b, ok := apServiceBinding(s, next.ID); ok {
			for _, r := range b.Radios {
				rows = append(rows, TemplateWLANBinding{s.ID, r.Radio, r.WLAN, r.VLAN})
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Radio != rows[j].Radio {
			return rows[i].Radio < rows[j].Radio
		}
		return rows[i].WLAN < rows[j].WLAN
	})
	next.WLANBindings = rows
	return nil
}
