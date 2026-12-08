package admin

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type MulticastGroup struct {
	NativeIP *NativeIPState `json:"native_ip_state,omitempty"`

	IP      string `json:"ip"`
	Enabled bool   `json:"enabled"`
	Relay   bool   `json:"relay"` // original relay: 1=unicast forwarding, 0=multicast forwarding
}

func validateMulticastGroups(rows []MulticastGroup) error {
	if len(rows) > 32 {
		return fmt.Errorf("组播 IP 列表最多 32 项")
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if _, _, err := net.ParseCIDR(r.IP); err == nil {
			return fmt.Errorf("组播白名单每项仅支持单个 IP 地址，不支持网段；展开后仍最多 32 项")
		}
		ip := net.ParseIP(r.IP)
		if ip == nil || !ip.IsMulticast() || seen[ip.String()] {
			return fmt.Errorf("组播 IP 无效或重复")
		}
		seen[ip.String()] = true
	}
	return nil
}
func multicastGroupValue(rows []MulticastGroup) []byte {
	b := make([]byte, 4)
	count := uint32(0)
	knownSlots := true
	for _, r := range rows {
		if _, err := nativeIPSlot(r); err != nil {
			knownSlots = false
			break
		}
	}
	if knownSlots {
		rows = slices.Clone(rows)
		slices.SortStableFunc(rows, func(a, b MulticastGroup) int {
			left, _ := nativeIPSlot(a)
			right, _ := nativeIPSlot(b)
			return int(left) - int(right)
		})
	}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		ip, err := nativeIPAddress(r.IP)
		if err != nil {
			continue // Invalid addresses are rejected before configuration publication.
		}
		b = append(b, nativeIPRelay(r), ip[0])
		if ip[0] == 1 {
			b = append(b, ip[4:8]...)
		} else {
			b = append(b, ip[4:20]...)
		}
		count++
	}
	binary.BigEndian.PutUint32(b, count)
	return b
}

// A native change callback sends even a zero-count collector result. The
// enter-RUN helper skips that result. Historical ownership cannot distinguish
// the two, and must not turn a later connection into a live deletion event.
type multicastChange struct {
	Connection time.Time
	Version    string
}

func multicastRecipient(ap cweng.APStatus) bool {
	role := roamingRole(ap)
	return ap.ConfigurationActive() && ap.HasCapability(43) && (role <= 4 || role == 6 || role == 8)
}

func multicastConfigurationVersion(rows []MulticastGroup) string {
	if len(rows) == 0 {
		rows = nil
	}
	return configurationKey(rows, time.Time{})
}

// m.mu held, after the durable configuration write succeeds. Keep the event
// bound to its recipients' sessions, independently of config/master epochs:
// an unrelated config edit must not lose a pending clear or its retry.
func (m *Manager) noteMulticastChangeLocked(previous, next Config) {
	version := multicastConfigurationVersion(next.MulticastGroups)
	if version == multicastConfigurationVersion(previous.MulticastGroups) {
		return
	}
	if m.multicastChanges == nil {
		m.multicastChanges = map[string]multicastChange{}
	}
	for id, ap := range m.known {
		if !multicastRecipient(ap) {
			delete(m.multicastChanges, id)
			continue
		}
		m.multicastChanges[id] = multicastChange{ap.ConnectedAt, version}
		key := id + "/multicast-groups"
		delete(m.applied, key)
		delete(m.masterReplayVersions, key)
	}
}

func (m *Manager) applyMulticastGroups(ctx context.Context, ap cweng.APStatus, cfg Config) {
	if !multicastRecipient(ap) {
		return
	}
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	version := multicastConfigurationVersion(cfg.MulticastGroups)
	m.mu.Lock()
	change, pending := m.multicastChanges[ap.ID]
	pending = pending && change.Connection.Equal(ap.ConnectedAt) && change.Version == version
	m.mu.Unlock()
	value := multicastGroupValue(cfg.MulticastGroups)
	if binary.BigEndian.Uint32(value) == 0 && !pending {
		return
	}
	key := ap.ID + "/multicast-groups"
	policyVersion := configurationKey(cfg.MulticastGroups, ap.ConnectedAt)
	m.mu.Lock()
	st := m.status[key]
	done := m.applied[key] == policyVersion && (st.State != "failed" || time.Since(st.At) < 30*time.Second)
	if done || !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	// serv_packet_send returns on submission, before the ACK. Only the
	// live-change callback updates the checksum and starts its send timer,
	// and only after submission succeeds. The enter-RUN helper does neither.
	ticket, err := m.engine.QueueAP(m.itemContext(ctx, "multicast-groups"), ap, 7, []capwap.Element{privateSetting(0x74, value)})
	if err == nil && pending {
		m.dirtyMasterPolicyLocked(ap, generation, "multicast-groups", policyVersion)
		m.requestChecksumTimerLocked(ap)
	}
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	if err == nil && pending {
		view := effectiveRadioConfig(cfg, ap)
		view.Services = wlanPolicyServices(view.Services)
		commitVersion := configurationKey(configurationCommitSnapshot{view, ap.ConnectedAt, revision}, ap.ConnectedAt)
		if delivery, valid := m.submitChecksumCommit(ctx, ap, view, cfg, generation, revision, commitVersion, true, time.Time{}); valid && delivery != nil {
			if delivery.preparationFailed {
				err = delivery.err
			} else {
				go m.finishChecksumDelivery(ctx, delivery)
			}
		}
	}
	if err == nil {
		_, err = ticket.Wait(ctx)
	}
	st = ApplyStatus{AP: ap.ID, Service: "multicast-groups", State: "acknowledged", At: time.Now()}
	if err != nil {
		st.State, st.Error = "failed", err.Error()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return
	}
	m.applied[key], m.status[key] = policyVersion, st
	if pending && m.multicastChanges[ap.ID] == change && err == nil {
		delete(m.multicastChanges, ap.ID)
	}
}
func (m *Manager) multicastRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/multicast-groups", func(w http.ResponseWriter, r *http.Request) {
		var rows []MulticastGroup
		if err := decodeManagement(w, r, &rows); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		next := m.config
		if err := planNativeIPUpdate(&next, rows); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if err := m.saveManagement(next); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		jsonReply(w, 202, map[string]string{"status": "saved"})
	})
}
