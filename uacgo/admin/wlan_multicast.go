package admin

import (
	"context"
	"encoding/binary"
	"fmt"
	"reflect"
	"slices"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func multicastGlobalFields(x MulticastOptions) MulticastOptions {
	x.ConfigureGlobal, x.Snooping, x.Query = true, false, false
	return x
}

// Preserve the existing service editor/API while storing its explicit global
// edits in the native global source. An unrelated edit of a restored SQL row
// must not replace different UCI globals.
func promoteServiceMulticastGlobal(cfg *Config, previous *Service, next Service) {
	x := serviceOptions(next).Multicast
	if x == nil || !x.ConfigureGlobal {
		return
	}
	global := multicastGlobalFields(*x)
	if previous != nil {
		if old := serviceOptions(*previous).Multicast; old != nil && multicastGlobalFields(*old) == global {
			return
		}
	}
	cfg.Multicast = &global
}

// Global parameter propagation changes the checksum DB, but does not invoke
// the native per-binding ADD/DELETE producer or reset roaming stations.
func wlanPacketPolicyService(s Service) Service {
	o := serviceOptions(s)
	x := o.Multicast
	o.Multicast = nil
	if x != nil && (x.Snooping || x.Query) {
		o.Multicast = &MulticastOptions{Snooping: x.Snooping, Query: x.Query}
	}
	s.Options = &o
	return s
}

// Older uacgo files stored one global setting in each service. Accept that
// representation only when unambiguous; SQL service rows are not the native
// global source. New backup imports retain the independent UCI settings.
func multicastGlobalOptions(cfg Config) (MulticastOptions, error) {
	if cfg.Multicast != nil {
		return multicastGlobalFields(*cfg.Multicast), nil
	}
	x := MulticastOptions{ConfigureGlobal: true, GlobalSnooping: true, Rate2G: 1, Rate5G: 6, QueryInterval: 60, MaxResponse: 10}
	found := false
	for _, s := range cfg.Services {
		if p := serviceOptions(s).Multicast; p != nil && p.ConfigureGlobal {
			next := multicastGlobalFields(*p)
			if found && next != x {
				return x, fmt.Errorf("legacy per-service multicast globals disagree; explicit multicast settings required")
			}
			x, found = next, true
		}
	}
	return x, nil
}

// The global JCS callback copies its fields into every service DB record.
// Restore does not: existing SQL records and the global UCI source can differ.
func prepareMulticastGlobalUpdate(previous, next Config) Config {
	if next.Multicast == nil || reflect.DeepEqual(previous.Multicast, next.Multicast) {
		return next
	}
	next.Services = slices.Clone(next.Services)
	for i, s := range next.Services {
		o := serviceOptions(s)
		x := multicastGlobalFields(*next.Multicast)
		if o.Multicast != nil {
			x.Snooping, x.Query = o.Multicast.Snooping, o.Multicast.Query
		}
		o.Multicast = &x
		next.Services[i].Options = &o
	}
	return next
}

// Original 5e7f58 emits one rate for every radio (first radio is 2G,
// subsequent radios are 5G), independently of WLAN bindings. V6 c9 features
// remain independently gated and share the global producer, not WLAN ADD.
func multicastParameterElements(x MulticastOptions, ap cweng.APStatus) []capwap.Element {
	if !ap.HasCapability(43) {
		return nil
	}
	legacy := []byte{boolean(x.GlobalSnooping), boolean(x.DropUnknown), 0}
	mcs := []byte{0}
	for radio := 1; radio <= ap.Radios; radio++ {
		rate, kind := x.Rate5G, x.RateType5G
		if radio == 1 {
			rate, kind = x.Rate2G, x.RateType2G
		}
		if kind == 0 {
			legacy[2]++
			// Both V4 entry and live-change callers pass the low byte.
			legacy = append(legacy, byte(radio), 0, byte(rate))
		} else if ap.SupportsMulticastMCS() {
			mcs[0]++
			mcs = append(mcs, byte(radio), byte(rate))
		}
	}
	out := []capwap.Element{privateSetting(0x70, legacy)}
	ext := []byte{0, 0}
	if ap.HasCapability(99) && ap.SubCapabilities[99]&1 != 0 {
		ext[1]++
		ext = append(ext, 0, 1, boolean(x.ToUnicast))
	}
	if mcs[0] != 0 {
		ext[1]++
		ext = append(ext, 1, byte(len(mcs)))
		ext = append(ext, mcs...)
	}
	if ext[1] != 0 {
		out = append(out, privateSetting(0xc9, ext))
	}
	return append(out, privateSetting(0x72, []byte{byte(x.QueryInterval >> 8), byte(x.QueryInterval), byte(x.MaxResponse)}))
}

func (m *Manager) noteMulticastParameterChangeLocked(previous, next Config) {
	old, oldErr := multicastGlobalOptions(previous)
	x, err := multicastGlobalOptions(next)
	if err != nil || oldErr == nil && old == x {
		return
	}
	if m.multicastParamChanges == nil {
		m.multicastParamChanges = map[string]multicastChange{}
	}
	for id, ap := range m.known {
		if multicastRecipient(ap) {
			m.multicastParamChanges[id] = multicastChange{ap.ConnectedAt, configurationKey(x, time.Time{})}
		}
	}
}

// inventoryMu and mu held. Original send returns at submission; a negative
// ACK later does not undo another helper or defer its checksum timer.
func (m *Manager) queueMulticastParametersLocked(ctx context.Context, ap cweng.APStatus) []*checksumDelivery {
	if !multicastRecipient(ap) {
		return nil
	}
	x, err := multicastGlobalOptions(m.config)
	if err != nil {
		m.event("wlan.multicast_global_source_unresolved", "ap_id", ap.ID, "error", err.Error())
		return nil
	}
	change, pending := m.multicastParamChanges[ap.ID]
	pending = pending && change.Connection.Equal(ap.ConnectedAt) && change.Version == configurationKey(x, time.Time{})
	var deliveries []*checksumDelivery
	allQueued := true
	for _, element := range multicastParameterElements(x, ap) {
		typ := binary.BigEndian.Uint16(element.Value[6:])
		kind := fmt.Sprintf("multicast-parameters:%d", typ)
		key, version := ap.ID+"/"+kind, configurationKey(element, ap.ConnectedAt)
		if m.applied[key] == version {
			continue
		}
		if _, err := m.engine.QueueAP(ctx, ap, 7, []capwap.Element{element}); err != nil {
			allQueued = false
			m.event("wlan.multicast_parameter_queue_failed", "ap_id", ap.ID, "private_type", typ, "error", err.Error())
			continue
		}
		m.applied[key] = version
		if pending && typ != 0xc9 && ap.SupportsConfigurationChecksum() {
			generation := m.masterPolicyGenerations[ap.ID]
			m.dirtyMasterPolicyLocked(ap, generation, kind, version)
			cfg := effectiveRadioConfig(m.config, ap)
			cfg.Services = wlanPolicyServices(cfg.Services)
			revision := m.batchRevision[ap.ID]
			commitVersion := configurationKey(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}, ap.ConnectedAt)
			delivery, _ := m.submitChecksumCommitLocked(ctx, ap, cfg, m.config, generation, revision, commitVersion, true, time.Time{})
			if delivery != nil {
				deliveries = append(deliveries, delivery)
			}
		}
	}
	if pending && allQueued {
		delete(m.multicastParamChanges, ap.ID)
	}
	return deliveries
}

type wlanMulticastDelivery struct {
	Checksums []*checksumDelivery
	Groups    *multicastGroupDelivery
}

func (m *Manager) observeWLANMulticastDelivery(d *wlanMulticastDelivery) {
	if d == nil {
		return
	}
	for _, checksum := range d.Checksums {
		m.observeChecksumDelivery(checksum)
	}
	m.observeMulticastGroupDelivery(d.Groups)
}

func (m *Manager) queueWLANMasterMulticastLocked(ctx context.Context, ap cweng.APStatus) *wlanMulticastDelivery {
	d := &wlanMulticastDelivery{Checksums: m.queueMulticastParametersLocked(ctx, ap)}
	if state := m.wlanPacketStateLocked(ap); state.MulticastMaster {
		m.queueWLANMulticastSwitchesLocked(ap)
		d.Groups = m.queueMulticastGroupsLocked(ctx, ap, m.config, true)
		state.MulticastMaster = false
	}
	return d
}

func (m *Manager) applyPendingMulticastParameters(ctx context.Context, ap cweng.APStatus) {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	var deliveries []*checksumDelivery
	if change, pending := m.multicastParamChanges[ap.ID]; pending && change.Connection.Equal(ap.ConnectedAt) && m.masterPolicyCurrentLocked(ap, generation) {
		deliveries = m.queueMulticastParametersLocked(ctx, ap)
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	for _, delivery := range deliveries {
		m.observeChecksumDelivery(delivery)
	}
}

// mu held. Native wserv_db_for_each_entry_bind_ap snapshots the logical DB,
// rather than the packet worker's last ADD/DELETE cache. Disabled RDs are
// excluded; capability63 retains disabled services. Both collectors include
// every binding, including switches whose value is zero.
func (m *Manager) wlanMulticastSwitchElementsLocked(ap cweng.APStatus) []capwap.Element {
	if !multicastRecipient(ap) {
		return nil
	}
	cfg := effectiveRadioConfig(m.config, ap)
	type row struct{ radio, wlan, snoop, query byte }
	var rows []row
	now := time.Now()
	for _, s := range cfg.Services {
		if s.Deleting || !s.Enabled && !ap.HasCapability(63) || !serviceOptions(s).Schedule.active(now) && !ap.HasCapability(63) {
			continue
		}
		state, err := projectNativeWLANState(s)
		if err != nil {
			continue
		}
		for radio, wlan := range m.assignments[ap.ID][s.ID] {
			if wlan != 0 && !radioDisabled(cfg, ap.ID, radio) {
				rows = append(rows, row{radio, wlan, state.Core[515-300], state.Core[516-300]})
			}
		}
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.radio != b.radio {
			return int(a.radio) - int(b.radio)
		}
		return int(a.wlan) - int(b.wlan)
	})
	snoop := binary.BigEndian.AppendUint32(nil, uint32(len(rows)))
	query := binary.BigEndian.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		snoop = append(snoop, r.radio, r.wlan, r.snoop)
		query = append(query, r.radio, r.wlan, r.query)
	}
	return []capwap.Element{privateSetting(0x71, snoop), privateSetting(0x73, query)}
}

// Native empty-worker and enter-RUN helpers submit each collector separately.
// A failed first send must not cancel the query send or postpone MD5 arming
// until an ACK. QueueAP accepts work without invoking completion inline.
// mu held; immutable packets retain the accepted connection's identity.
func (m *Manager) queueWLANMulticastSwitchesLocked(ap cweng.APStatus) {
	for _, element := range m.wlanMulticastSwitchElementsLocked(ap) {
		_, err := m.engine.QueueAP(context.Background(), ap, 7, []capwap.Element{element})
		if err != nil {
			m.event("wlan.multicast_switch_queue_failed", "ap_id", ap.ID, "private_type", binary.BigEndian.Uint16(element.Value[6:]), "error", err.Error())
		}
	}
}
