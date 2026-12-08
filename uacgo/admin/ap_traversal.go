package admin

import (
	"sort"
	"uacgo/cweng"
)

// apmngr_db_foreach_proc snapshots the group list, then each group's member
// list. Moving an AP appends it to its new group; reconnecting an existing DB
// entry does not move it. This is distinct from sorting the active CAPs.
type apTraversal struct {
	Groups  []string
	Members map[string][]string
	Entries map[string]uint32
}

func (m *Manager) syncAPTraversalLocked(cfg Config, reset bool) {
	groups := []string{""}
	valid := map[string]bool{"": true}
	for _, g := range cfg.Groups {
		if g.ID != "vendor-group-0" && !valid[g.ID] {
			groups = append(groups, g.ID)
			valid[g.ID] = true
		}
	}
	membership := make(map[string]string, len(cfg.APProfiles))
	for _, profile := range cfg.APProfiles {
		group := profile.Group
		if group == "vendor-group-0" || !valid[group] {
			group = "" // Imported native group0 and the implicit default share one list.
		}
		membership[profile.AP] = group
	}
	retired := make(map[string]bool, len(cfg.RetiredAPs))
	for _, id := range cfg.RetiredAPs {
		retired[id] = true
	}
	if reset || m.apTraversal == nil {
		m.apTraversal = &apTraversal{Members: map[string][]string{}, Entries: map[string]uint32{}}
	}
	s := m.apTraversal
	var prior []string
	for _, group := range s.Groups {
		prior = append(prior, s.Members[group]...)
	}
	keptGroups := s.Groups[:0]
	seenGroups := make(map[string]bool, len(groups))
	for _, group := range s.Groups {
		if valid[group] {
			keptGroups = append(keptGroups, group)
			seenGroups[group] = true
		} else {
			delete(s.Members, group)
		}
	}
	s.Groups = keptGroups
	for _, group := range groups {
		if !seenGroups[group] {
			s.Groups = append(s.Groups, group)
		}
	}
	assigned := map[string]bool{}
	for _, group := range s.Groups {
		kept := s.Members[group][:0]
		for _, id := range s.Members[group] {
			ap, exists := m.known[id]
			if exists && !retired[id] && membership[id] == group && s.Entries[id] == ap.EntryID {
				kept = append(kept, id)
				assigned[id] = true
			}
		}
		s.Members[group] = kept
	}
	// Imported profiles retain SQLite row order. A bulk membership edit
	// likewise supplies its AP order; existing members keep their positions.
	order := make([]string, 0, len(m.known))
	for _, profile := range cfg.APProfiles {
		order = append(order, profile.AP)
	}
	order = append(order, prior...)
	remaining := make([]cweng.APStatus, 0, len(m.known))
	for id, ap := range m.known {
		ap.ID = id
		remaining = append(remaining, ap)
	}
	sort.SliceStable(remaining, func(i, j int) bool {
		if remaining[i].EntryID != remaining[j].EntryID {
			return remaining[i].EntryID < remaining[j].EntryID
		}
		return remaining[i].ID < remaining[j].ID
	})
	for _, ap := range remaining {
		order = append(order, ap.ID)
	}
	for _, id := range order {
		ap, exists := m.known[id]
		if !exists || assigned[id] || retired[id] {
			continue
		}
		group := membership[id]
		s.Members[group] = append(s.Members[group], id)
		s.Entries[id], assigned[id] = ap.EntryID, true
	}
	for id := range s.Entries {
		if !assigned[id] {
			delete(s.Entries, id)
		}
	}
}

func (m *Manager) forgetAPTraversalLocked(id string) {
	if s := m.apTraversal; s != nil {
		for group, members := range s.Members {
			kept := members[:0]
			for _, member := range members {
				if member != id {
					kept = append(kept, member)
				}
			}
			s.Members[group] = kept
		}
		delete(s.Entries, id)
	}
}
