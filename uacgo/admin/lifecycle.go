package admin

import (
	"fmt"
	"net/http"
	"strconv"
)

type ServiceBinding struct {
	AP    string `json:"ap_id"`
	Radio uint8  `json:"radio_id"`
	VLAN  int    `json:"vlan"`
}

// An AP copy writes a concrete DB binding list, independently of the global
// selectors used to bind future APs. An empty Radios list means unbound here.
type ServiceAPBinding struct {
	AP     string                `json:"ap_id"`
	Radios []ServiceRadioBinding `json:"radios"`
}

type ServiceRadioBinding struct {
	Radio uint8 `json:"radio_id"`
	WLAN  uint8 `json:"wlan_id"`
	VLAN  int   `json:"vlan"`
}

func apServiceBinding(s Service, ap string) (ServiceAPBinding, bool) {
	for _, b := range s.APBindings {
		if b.AP == ap {
			return b, true
		}
	}
	return ServiceAPBinding{}, false
}

func requestedWLAN(s Service, ap string, radio uint8) uint8 {
	if b, ok := apServiceBinding(s, ap); ok {
		for _, r := range b.Radios {
			if r.Radio == radio {
				return r.WLAN
			}
		}
	}
	return 0
}

func copiedWLANMatches(s Service, ap string, radio, slot uint8) bool {
	if b, ok := apServiceBinding(s, ap); ok {
		for _, r := range b.Radios {
			if r.Radio == radio {
				return r.WLAN == slot
			}
		}
		return false
	}
	return true
}

func binding(s Service, ap string, radio uint8) (bool, int) {
	if b, ok := apServiceBinding(s, ap); ok {
		for _, r := range b.Radios {
			if r.Radio == radio {
				return true, r.VLAN
			}
		}
		return false, 0
	}
	if len(s.Bindings) == 0 {
		return !s.BindingsExplicit, serviceOptions(s).VLAN
	}
	for _, b := range s.Bindings {
		if b.AP == ap && b.Radio == radio {
			return true, b.VLAN
		}
	}
	return false, 0
}
func (m *Manager) deleteServiceHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.config
	next.Services = append([]Service{}, m.config.Services...)
	found := false
	for i, s := range next.Services {
		if s.ID == r.PathValue("id") {
			s.Enabled = false
			s.Deleting = true
			next.Services[i] = s
			found = true
		}
	}
	if !found {
		jsonReply(w, 404, map[string]string{"error": "无线服务不存在"})
		return
	}
	next.Version++
	if err := m.persistConfigLocked(next, managementUser); err != nil {
		jsonReply(w, 500, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 202, map[string]string{"status": "deleting"})
}

// Logical service deletion does not await an AP ACK. Unassigned Owned slots
// retain anonymous deletion intent even for offline APs and across restart.
func (m *Manager) finishDeletions() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareKnownWLANUnbindsLocked(m.config); err != nil {
		m.event("wlan.unbind_persist_failed", "error", err.Error())
		return
	}
	next := m.config
	next.Services = []Service{}
	removed := []string{}
	for _, s := range m.config.Services {
		owned := false
		for _, services := range m.assignments {
			owned = owned || len(services[s.ID]) > 0
		}
		if s.Deleting && !owned {
			removed = append(removed, s.ID)
		} else {
			next.Services = append(next.Services, s)
		}
	}
	if len(removed) == 0 {
		return
	}
	next.Templates = append([]APTemplate{}, next.Templates...)
	for i := range next.Templates {
		rows := next.Templates[i].WLANBindings
		if rows == nil {
			continue
		}
		kept := []TemplateWLANBinding{}
		for _, row := range rows {
			if !hasString(removed, row.Service) {
				kept = append(kept, row)
			}
		}
		next.Templates[i].WLANBindings = kept
	}
	next.Version++
	if m.persistConfigLocked(next, managementUser) != nil {
		return
	}
	for key, status := range m.status {
		for _, id := range removed {
			if status.Service == id {
				delete(m.status, key)
				delete(m.applied, key)
			}
		}
	}
}
func (m *Manager) radioDefaultsHTTP(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("radio_id"))
	if err != nil {
		jsonReply(w, 400, map[string]string{"error": "射频编号无效"})
		return
	}
	for _, ap := range m.APs() {
		if ap.ID != r.URL.Query().Get("ap_id") {
			continue
		}
		for _, c := range ap.Capabilities {
			if int(c.RadioID) == n {
				jsonReply(w, 200, defaultAPRadio(ap, c).Advanced)
				return
			}
		}
	}
	jsonReply(w, 404, map[string]string{"error": "设备尚未上报此射频能力"})
}
func validateBindings(s Service) error {
	pending := map[WLANRefreshTarget]bool{}
	for _, p := range s.BindingRefreshPending {
		if (p.AP == "") == (p.Template == "") || (p.Kind != "refresh" && p.Kind != "sync" && p.Kind != "parent") || (p.Template != "" && p.Kind != "refresh") || pending[p] {
			return fmt.Errorf("无线绑定待办目标无效或重复")
		}
		pending[p] = true
	}
	aps := map[string]bool{}
	for _, b := range s.APBindings {
		if b.AP == "" || aps[b.AP] {
			return fmt.Errorf("AP 独立绑定为空或重复")
		}
		aps[b.AP] = true
		radios := map[uint8]bool{}
		for _, r := range b.Radios {
			if r.Radio < 1 || r.Radio > 31 || radios[r.Radio] || r.WLAN < 1 || r.WLAN > 16 || r.VLAN < 0 || r.VLAN > 4094 {
				return fmt.Errorf("AP 独立射频 / WLAN / VLAN 绑定无效")
			}
			radios[r.Radio] = true
		}
	}
	seen := map[string]bool{}
	for _, b := range s.Bindings {
		k := fmt.Sprintf("%s/%d", b.AP, b.Radio)
		if b.AP == "" || b.Radio < 1 || b.Radio > 31 || b.VLAN < 0 || b.VLAN > 4094 || seen[k] {
			return fmt.Errorf("AP / 射频 / VLAN 绑定无效")
		}
		seen[k] = true
	}
	return nil
}
