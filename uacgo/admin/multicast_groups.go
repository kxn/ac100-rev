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
	Event      uint64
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
	for _, ap := range m.multicastRecipientsLocked() {
		id := ap.ID
		event := m.appendMulticastEventLocked(ap, "multicast-groups", configurationKey(next.MulticastGroups, ap.ConnectedAt), []capwap.Element{privateSetting(0x74, multicastGroupValue(next.MulticastGroups))})
		m.multicastChanges[id] = multicastChange{Connection: ap.ConnectedAt, Version: version, Event: event.ID}
		key := id + "/multicast-groups"
		delete(m.applied, key)
		delete(m.masterReplayVersions, key)
	}
}

type multicastGroupDelivery struct {
	AP         cweng.APStatus
	Generation uint64
	Version    string
	Ticket     *cweng.CommandTicket
	Checksum   *checksumDelivery
	Error      error
}

// inventoryMu and mu held. Initial/master helpers read the current DB and skip
// an empty list. Live callbacks have separate captured payloads and arm MD5.
func (m *Manager) queueMulticastGroupsLocked(ctx context.Context, ap cweng.APStatus, cfg Config, master bool) *multicastGroupDelivery {
	if !multicastRecipient(ap) {
		return nil
	}
	_, _, current := m.masterPolicyContextLocked(ctx, ap)
	if !current {
		return nil
	}
	value := multicastGroupValue(cfg.MulticastGroups)
	if binary.BigEndian.Uint32(value) == 0 {
		return nil
	}
	key := ap.ID + "/multicast-groups"
	version := configurationKey(cfg.MulticastGroups, ap.ConnectedAt)
	if !master && m.applied[key] == version {
		return nil
	}
	return m.queueMulticastGroupPayloadLocked(ctx, ap, value, version)
}

// Payload and recipient were captured by the callback's collector. A later
// master epoch must not turn that immutable live command into an initial send.
func (m *Manager) queueMulticastGroupPayloadLocked(ctx context.Context, ap cweng.APStatus, value []byte, version string) *multicastGroupDelivery {
	generation := m.masterPolicyGenerations[ap.ID]
	key := ap.ID + "/multicast-groups"
	d := &multicastGroupDelivery{AP: ap, Generation: generation, Version: version}
	d.Ticket, d.Error = m.engine.QueueAP(m.itemContext(ctx, "multicast-groups"), ap, 7, []capwap.Element{privateSetting(0x74, value)})
	if d.Error != nil {
		delete(m.multicastGroupFlights, ap.ID)
		m.status[key] = ApplyStatus{AP: ap.ID, Service: "multicast-groups", State: "failed", Error: d.Error.Error(), At: time.Now()}
		return d
	}
	if m.multicastGroupFlights == nil {
		m.multicastGroupFlights = map[string]*multicastGroupDelivery{}
	}
	m.multicastGroupFlights[ap.ID] = d
	m.applied[key] = version
	m.status[key] = ApplyStatus{AP: ap.ID, Service: "multicast-groups", State: "queued", At: time.Now()}

	return d
}

// Register only after releasing manager locks: an already-completed ticket
// calls OnComplete synchronously. Observer cancellation cannot finish delivery.
func (m *Manager) observeMulticastGroupDelivery(d *multicastGroupDelivery) {
	if d == nil {
		return
	}
	m.observeChecksumDelivery(d.Checksum)
	if d.Ticket == nil {
		return
	}
	d.Ticket.OnComplete(func(_ cweng.CommandResult, err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.multicastGroupFlights[d.AP.ID] != d {
			return
		}
		delete(m.multicastGroupFlights, d.AP.ID)
		if !m.masterPolicyCurrentLocked(d.AP, d.Generation) {
			return
		}
		st := ApplyStatus{AP: d.AP.ID, Service: "multicast-groups", State: "acknowledged", At: time.Now()}
		if err != nil {
			st.State, st.Error = "failed", err.Error()
		}
		m.status[d.AP.ID+"/multicast-groups"] = st
	})
}

func (m *Manager) dispatchMulticastGroups(ctx context.Context, ap cweng.APStatus, cfg Config, pendingOnly bool) *multicastGroupDelivery {
	if err := ctx.Err(); err != nil {
		return nil
	}
	deliveries := m.dispatchMulticastEvents(ctx)
	if pendingOnly {
		return nil
	}
	var last *multicastGroupDelivery
	for _, d := range deliveries {
		if d.AP.ID == ap.ID {
			last = d
		}
	}
	if last != nil {
		return last
	}
	ctx, _, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return nil
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	for _, event := range m.multicastEvents {
		if event.AP.ID == ap.ID && event.AP.ConnectedAt.Equal(ap.ConnectedAt) {
			m.mu.Unlock()
			m.inventoryMu.Unlock()
			return nil // An unsent live event must not become a newer initial send.
		}
	}
	d := m.queueMulticastGroupsLocked(ctx, ap, cfg, false)
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	m.observeMulticastGroupDelivery(d)
	return d
}

// Reconcile's early independent callback never waits for the AP. The later
// optional observer returns immediately once that producer accepted the list.
func (m *Manager) applyPendingMulticastGroups(ctx context.Context, ap cweng.APStatus) {
	m.dispatchMulticastGroups(ctx, ap, Config{}, true)
}

func (m *Manager) applyMulticastGroups(ctx context.Context, ap cweng.APStatus, cfg Config) {
	d := m.dispatchMulticastGroups(ctx, ap, cfg, false)
	if d != nil && d.Ticket != nil {
		_, _ = d.Ticket.Wait(ctx)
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
