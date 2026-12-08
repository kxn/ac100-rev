package admin

import (
	"reflect"
	"slices"
	"sort"
	"uacgo/cweng"
)

type WLANRefreshTarget struct {
	AP       string `json:"ap_id,omitempty"`
	Template string `json:"template_id,omitempty"`
	Kind     string `json:"kind"`
}

func wlanPolicyServices(services []Service) []Service {
	// Pending work and checksum provenance are not wire policy. The native
	// checksum adapter must consume the retained source before this view.
	out := slices.Clone(services)
	for i := range out {
		out[i].BindingRefreshPending = nil
		out[i].NativeWLAN = nil
	}
	return out
}

func withoutWLANRefreshTarget(rows []WLANRefreshTarget, target WLANRefreshTarget) []WLANRefreshTarget {
	return slices.DeleteFunc(slices.Clone(rows), func(p WLANRefreshTarget) bool {
		return (target.AP == "" || p.AP == target.AP) && (target.Template == "" || p.Template == target.Template) && (target.Kind == "" || p.Kind == target.Kind)
	})
}

func addWLANRefresh(cfg *Config, id string, target WLANRefreshTarget) {
	cfg.Services = slices.Clone(cfg.Services)
	for i := range cfg.Services {
		if cfg.Services[i].ID == id && !slices.Contains(cfg.Services[i].BindingRefreshPending, target) {
			cfg.Services[i].BindingRefreshPending = append(slices.Clone(cfg.Services[i].BindingRefreshPending), target)
		}
	}
}
func removeWLANRefresh(cfg *Config, id string, target WLANRefreshTarget) {
	cfg.Services = slices.Clone(cfg.Services)
	for i := range cfg.Services {
		if cfg.Services[i].ID == id {
			cfg.Services[i].BindingRefreshPending = withoutWLANRefreshTarget(cfg.Services[i].BindingRefreshPending, target)
		}
	}
}
func serviceByID(cfg Config, id string) (Service, bool) {
	for _, s := range cfg.Services {
		if s.ID == id {
			return s, true
		}
	}
	return Service{}, false
}

// The remove pass uses the frequency's ordinal, separately from the auto-bind
// mask's carry behavior on unknown bands. It also removes a changed VLAN even
// when the frequency remains selected.
func nativeRefreshBindingInvalid(band int, ordinal uint32, vlan, desired int, mask uint16) bool {
	if band == -1 {
		return false
	}
	bit := uint32(1) << ((ordinal - 1) & 31)
	if band == 1 {
		bit = (bit & 255) << 8
	}
	return uint16(bit)&^mask != 0 || vlan != desired
}
func nativeRefreshRadioPositions(ap cweng.APStatus) map[uint8][2]int {
	caps := slices.Clone(ap.Capabilities)
	sort.Slice(caps, func(i, j int) bool { return caps[i].RadioID < caps[j].RadioID })
	out := map[uint8][2]int{}
	two, five := 0, 0
	for _, c := range caps {
		band, ordinal := -1, five
		switch c.Band {
		case "2.4 GHz":
			band = 0
			two++
			ordinal = two
		case "5 GHz":
			band = 1
			five++
			ordinal = five
		case "6 GHz":
			band = 2
		}
		out[c.RadioID] = [2]int{band, ordinal}
	}
	return out
}
func refreshWLANSlots(rows map[uint8][]wlanCopySlot, s Service, ap cweng.APStatus, fill bool, cfg Config) {
	if s.AutoBindFrequencies == nil {
		return
	}
	positions := nativeRefreshRadioPositions(ap)
	for radio, slots := range rows {
		pos, ok := positions[radio]
		if !ok {
			continue
		}
		for i, r := range slots {
			if r.Service == s.ID && nativeRefreshBindingInvalid(pos[0], uint32(pos[1]), r.VLAN, serviceOptions(s).VLAN, *s.AutoBindFrequencies) {
				slots[i] = wlanCopySlot{}
			}
		}
	}
	if !fill || s.Deleting {
		return
	}
	policy := s
	policy.APBindings = nil
	if !serviceTargets(policy, ap.ID, cfg) {
		return
	} // Go's optional AP/group scope, absent in native imports.
	for radio := range nativeAutoBindingRadios(ap, *s.AutoBindFrequencies) {
		autoBindWLANSlots(rows[radio], s.ID, serviceOptions(s).VLAN)
	}
}

// Capture the old logical row before publishing a changed default. Otherwise a
// legacy reservation would be read with the new default VLAN and never unbind.
func (m *Manager) seedRefreshRowsLocked(cfg *Config, old *Service, id string) {
	ids := make([]string, 0, len(m.known))
	for ap := range m.known {
		if !hasString(cfg.RetiredAPs, ap) {
			ids = append(ids, ap)
		}
	}
	sort.Strings(ids)
	cfg.Services = slices.Clone(cfg.Services)
	for i := range cfg.Services {
		s := &cfg.Services[i]
		if s.ID != id {
			continue
		}
		for _, ap := range ids {
			rows := []ServiceRadioBinding{}
			if old != nil {
				if b, ok := apServiceBinding(*old, ap); ok {
					rows = slices.Clone(b.Radios)
				} else if serviceTargets(*old, ap, m.config) {
					radios := []int{}
					for radio := range m.assignments[ap][id] {
						radios = append(radios, int(radio))
					}
					sort.Ints(radios)
					for _, radio := range radios {
						if bound, vlan := binding(*old, ap, uint8(radio)); bound {
							rows = append(rows, ServiceRadioBinding{uint8(radio), m.assignments[ap][id][uint8(radio)], vlan})
						}
					}
				}
			}
			s.APBindings = withoutAPServiceBinding(s.APBindings, ap)
			s.APBindings = append(s.APBindings, ServiceAPBinding{ap, rows})
		}
	}
}
func withoutAPServiceBinding(rows []ServiceAPBinding, ap string) []ServiceAPBinding {
	return slices.DeleteFunc(slices.Clone(rows), func(b ServiceAPBinding) bool { return b.AP == ap })
}

func (m *Manager) refreshServiceWLANsLocked(cfg *Config, old *Service, id string) {
	s, _ := serviceByID(*cfg, id)
	refresh := s.AutoBindFrequencies != nil && (old == nil || old.AutoBindFrequencies == nil || *old.AutoBindFrequencies != *s.AutoBindFrequencies || serviceOptions(*old).VLAN != serviceOptions(s).VLAN)
	if refresh {
		m.seedRefreshRowsLocked(cfg, old, id)
		for apID, ap := range m.known {
			if hasString(cfg.RetiredAPs, apID) {
				continue
			}
			b, _ := apServiceBinding(s, apID)
			if roamingRole(ap) <= 3 || len(b.Radios) > 0 || len(m.assignments[apID][id]) > 0 {
				addWLANRefresh(cfg, id, WLANRefreshTarget{AP: apID, Kind: "refresh"})
			}
		}
		for _, t := range cfg.Templates {
			if t.ApplyOnJoin && t.WLANBindings != nil {
				addWLANRefresh(cfg, id, WLANRefreshTarget{Template: t.ID, Kind: "refresh"})
			}
		}
	}
	oldPolicy := Service{}
	if old != nil {
		oldPolicy = *old
		oldPolicy.BindingRefreshPending = nil
		oldPolicy.NativeWLAN = nil
	}
	newPolicy := s
	newPolicy.BindingRefreshPending = nil
	newPolicy.NativeWLAN = nil
	if old == nil || !reflect.DeepEqual(oldPolicy, newPolicy) {
		for apID, ap := range m.known {
			if ap.MeshParent != "" && !hasString(cfg.RetiredAPs, apID) {
				addWLANRefresh(cfg, id, WLANRefreshTarget{AP: apID, Kind: "sync"})
			}
		}
	}
	m.resolvePendingWLANsLocked(cfg, cweng.APStatus{})
}

func templateRefreshAP(t APTemplate, known map[string]cweng.APStatus) (cweng.APStatus, bool) {
	ids := []string{}
	for id := range known {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var fallback cweng.APStatus
	for _, id := range ids {
		ap := known[id]
		if ap.ModelID != t.ModelID {
			continue
		}
		if _, err := wlanCopyCapacities(ap); err != nil {
			continue
		}
		if fallback.ID == "" {
			fallback = ap
		}
		if t.Hardware == "" || ap.HardwareVersion == t.Hardware {
			fallback = ap
			break
		}
	}
	if fallback.ID == "" {
		return fallback, false
	}
	fallback.ID = t.ID
	// A model template owns its RF rows too. Service refresh must rank its
	// stored physical frequencies, not whichever default band a live AP of
	// that model currently advertises.
	view, err := radioFrequencyAP(Config{APProfiles: []APProfile{{AP: t.ID, Options: t.Options}}}, fallback)
	if err != nil {
		return cweng.APStatus{}, false
	}
	fallback = view
	return fallback, true
}
func (m *Manager) refreshTemplateWLANLocked(cfg *Config, s Service, target WLANRefreshTarget, known map[string]cweng.APStatus) bool {
	if s.AutoBindFrequencies == nil {
		return true
	}
	for i, t := range cfg.Templates {
		if t.ID != target.Template {
			continue
		}
		ap, ok := templateRefreshAP(t, known)
		if !ok {
			return false
		}
		caps, _ := wlanCopyCapacities(ap)
		rows := map[uint8][]wlanCopySlot{}
		for radio, n := range caps {
			rows[radio] = make([]wlanCopySlot, n)
		}
		for _, r := range t.WLANBindings {
			if int(r.WLAN) > len(rows[r.Radio]) {
				return false
			}
			rows[r.Radio][r.WLAN-1] = wlanCopySlot{r.Service, r.VLAN}
		}
		// Templates are role0 database entries; their AP/group selectors do not apply.
		plain := s
		plain.APs, plain.Groups = nil, nil
		refreshWLANSlots(rows, plain, ap, true, *cfg)
		bindings := []TemplateWLANBinding{}
		radios := []int{}
		for radio := range rows {
			radios = append(radios, int(radio))
		}
		sort.Ints(radios)
		for _, radio := range radios {
			for slot, r := range rows[uint8(radio)] {
				if r.Service != "" {
					bindings = append(bindings, TemplateWLANBinding{r.Service, uint8(radio), uint8(slot + 1), r.VLAN})
				}
			}
		}
		cfg.Templates = slices.Clone(cfg.Templates)
		cfg.Templates[i].WLANBindings = bindings
		return true
	}
	return true // deleted templates are also removed by their editor
}

// A global sync enumerates CAP roles1/2/3, and every descendant reads that
// root's current DB snapshot. A pending record must not retain an old CAP
// after reparenting, so resolve the current ancestry on every attempt.
func wlanRefreshRoot(ap cweng.APStatus, known map[string]cweng.APStatus) (cweng.APStatus, bool, bool) {
	seen := map[string]bool{ap.ID: true}
	for parent := ap.MeshParent; parent != ""; {
		if seen[parent] {
			return cweng.APStatus{}, false, false
		}
		seen[parent] = true
		next, ok := known[parent]
		if !ok {
			return cweng.APStatus{}, false, false
		}
		if next.MeshParent == "" {
			role := roamingRole(next)
			return next, role >= 1 && role <= 3, true
		}
		parent = next.MeshParent
	}
	return cweng.APStatus{}, false, true
}
func rootRefreshPending(cfg Config, id string) bool {
	for _, s := range cfg.Services {
		for _, p := range s.BindingRefreshPending {
			if p.Kind == "refresh" && p.AP == id {
				return true
			}
		}
	}
	return false
}

func nativeWLANChildRole(role uint8) bool {
	return role == 4 || role == 5 || role == 6 || role == 8
}

// The Join listener emits model event12 only on a changed-model role5 -> 6
// transition. The AP DB already has the new model/capacities, while its role
// and CAP still belong to the old entry. It runs before the role/CAP edits.
func wlanModelJoinEvent(old, ap cweng.APStatus) bool {
	return old.ID != "" && old.ModelID != ap.ModelID && ap.ModelID != 0 && roamingRole(old) == 5 && roamingRole(ap) == 6 &&
		(!old.ConnectedAt.After(ap.ConnectedAt) || old.InventoryOnly && !ap.InventoryOnly)
}

func (m *Manager) refreshModelJoinWLANsLocked(cfg *Config, old, ap cweng.APStatus) bool {
	if !wlanModelJoinEvent(old, ap) || old.MeshParent == "" {
		return false
	}
	parent, ok := m.known[old.MeshParent]
	if !ok {
		m.event("ap.wlan_model_sync_unavailable", "ap_id", ap.ID, "parent", old.MeshParent, "reason", "parent_unknown")
		return false
	}
	intermediate := ap
	intermediate.Encapsulated, intermediate.ProductType, intermediate.MeshParent = true, 1, old.MeshParent
	before := cfg.Services
	if err := m.copyAPWLANBindingsLocked(cfg, parent, intermediate); err != nil {
		// Native model listeners ignore the sync return and Join proceeds.
		m.event("ap.wlan_model_sync_unavailable", "ap_id", ap.ID, "parent", parent.ID, "error", eventError(err))
		return false
	}
	return !reflect.DeepEqual(before, cfg.Services)
}

// apmngr_ap_capid_update emits event9 only after changing the CAP id. Its
// WLAN listener reads the direct CAP, including an intermediate RE or role0;
// this differs from the global sync's role1/2/3 root enumeration.
func (m *Manager) noteWLANCAPChangeLocked(old, ap cweng.APStatus) {
	if old.ID == "" || old.MeshParent == ap.MeshParent || len(m.config.Services) == 0 {
		return
	}
	if old.ConnectedAt.After(ap.ConnectedAt) && (!old.InventoryOnly || ap.InventoryOnly) {
		return
	}
	if m.wlanCAPEvents == nil {
		m.wlanCAPEvents = map[string]bool{}
	}
	m.wlanCAPEvents[ap.ID] = true
}

// Keep accepted events in memory until persistence succeeds. m.known already
// contains the new parent on a failed save, so comparing the next identical
// poll alone would lose the callback. Once persisted, the normal durable
// pending list handles missing parent/capacity facts across a restart.
func (m *Manager) prepareWLANFactsLocked(cfg *Config, fresh cweng.APStatus) bool {
	before := cfg.Services
	for id := range m.wlanCAPEvents {
		if hasString(cfg.RetiredAPs, id) {
			continue
		}
		for _, s := range cfg.Services {
			addWLANRefresh(cfg, s.ID, WLANRefreshTarget{AP: id, Kind: "parent"})
		}
	}
	m.resolvePendingWLANsLocked(cfg, fresh)
	changed := !reflect.DeepEqual(before, cfg.Services)
	if !changed {
		// Join can publish the same CAP before the following state callback.
		// An identical logical DB needs no second save or configuration wake.
		m.wlanCAPEvents = nil
	}
	return changed
}

func wlanParentSourcePending(cfg Config, id string) bool {
	for _, s := range cfg.Services {
		for _, p := range s.BindingRefreshPending {
			if p.AP == id && (p.Kind == "refresh" || p.Kind == "parent") {
				return true
			}
		}
	}
	return false
}

// No pending work means no cloning and no epoch/configuration change. Known
// facts may arrive through Join, a state callback, or a restored inventory.
func (m *Manager) resolvePendingWLANsLocked(cfg *Config, fresh cweng.APStatus) bool {
	type work struct {
		id     string
		target WLANRefreshTarget
	}
	tasks := []work{}
	for _, s := range cfg.Services {
		for _, p := range s.BindingRefreshPending {
			tasks = append(tasks, work{s.ID, p})
		}
	}
	if len(tasks) == 0 {
		return false
	}
	known := m.known
	if fresh.ID != "" {
		known = cloneMap(known)
		known[fresh.ID] = fresh
	}
	sort.Slice(tasks, func(i, j int) bool {
		a, b := tasks[i], tasks[j]
		if a.target.Kind != b.target.Kind {
			rank := map[string]int{"refresh": 0, "parent": 1, "sync": 2}
			return rank[a.target.Kind] < rank[b.target.Kind]
		}
		if a.id != b.id {
			return a.id < b.id
		}
		return a.target.AP+a.target.Template < b.target.AP+b.target.Template
	})
	changed := false
	for _, w := range tasks {
		s, ok := serviceByID(*cfg, w.id)
		if !ok || !slices.Contains(s.BindingRefreshPending, w.target) {
			continue
		}
		complete := false
		if w.target.AP != "" && hasString(cfg.RetiredAPs, w.target.AP) {
			complete = true
		} else if w.target.Template != "" {
			complete = m.refreshTemplateWLANLocked(cfg, s, w.target, known)
		} else if ap, exists := known[w.target.AP]; exists {
			if w.target.Kind == "refresh" {
				if s.AutoBindFrequencies == nil {
					complete = true
				} else if caps, err := wlanCopyCapacities(ap); err == nil {
					rows := m.wlanRowsForCopyLocked(*cfg, ap, caps)
					refreshWLANSlots(rows, s, ap, roamingRole(ap) <= 3, *cfg)
					setAPWLANRows(cfg, ap.ID, rows)
					complete = true
				}
			} else if w.target.Kind == "parent" {
				if ap.MeshParent == "" || !nativeWLANChildRole(roamingRole(ap)) {
					complete = true // CAP=-1 or a non-child role has no copy callback.
				} else if parent, ok := known[ap.MeshParent]; ok && parent.ID != ap.ID && !wlanParentSourcePending(*cfg, parent.ID) {
					if err := m.copyAPWLANBindingsLocked(cfg, parent, ap); err == nil {
						for _, other := range cfg.Services {
							removeWLANRefresh(cfg, other.ID, WLANRefreshTarget{AP: ap.ID, Kind: "parent"})
						}
						complete = true
					}
				}
			} else {
				parent, eligible, ancestryKnown := wlanRefreshRoot(ap, known)
				if ancestryKnown && !eligible {
					complete = true
				} else if eligible && !rootRefreshPending(*cfg, parent.ID) {
					if err := m.copyAPWLANBindingsLocked(cfg, parent, ap); err == nil {
						// This copied the complete source list, so it satisfies all service
						// sync intents for the child, not just the one which triggered it.
						for _, other := range cfg.Services {
							removeWLANRefresh(cfg, other.ID, WLANRefreshTarget{AP: ap.ID, Kind: "sync"})
						}
						complete = true
					}
				}
			}
		}
		if complete {
			removeWLANRefresh(cfg, w.id, w.target)
			changed = true
		}
	}
	return changed
}
