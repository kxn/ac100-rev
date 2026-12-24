package admin

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// The actual region DB is distinct from requested inheritance. The setter
// changes memory before RF callbacks and before asynchronous SQL enqueue.
type APRegionRecord struct {
	EntryID uint32 `json:"entry_id"`
	Region  uint8  `json:"region"`
}

// A region callback changes the existing child RF row; it does not request
// another CAP inheritance pass. Keep that result until a new RF input changes
// the normal Mesh view, rather than undoing it on the next reconciliation.
type RegionRadioState struct {
	AP        string `json:"ap_id"`
	Radio     uint8  `json:"radio_id"`
	EntryID   uint32 `json:"entry_id"`
	Baseline  string `json:"baseline"`
	Channel   int    `json:"native_channel"`
	Bandwidth int    `json:"bandwidth"`
	Common    bool   `json:"common"`
	Enabled   *bool  `json:"enabled,omitempty"`
}

type regionRFEdit struct {
	Common  bool
	Enabled bool
}

// Ordinary JCS RF edits overwrite the common record, including fields that
// happen to equal durable preferences. Its OFF branch writes only enable.
// A common-field hash cannot distinguish those producer intents. Retain an
// empty runtime row as a consumed-write marker so an old RF worker snapshot
// still reloads today's DB instead of restoring its pre-edit region values.
func (m *Manager) prepareRegionRFEditsLocked(next Config) (Config, bool) {
	if len(next.regionRFEdits) == 0 {
		return next, false
	}
	before := map[radioSlot]RadioSetting{}
	for slot := range next.regionRFEdits {
		ap, ok := m.known[slot.AP]
		if !ok {
			continue
		}
		for _, r := range effectiveRadioConfig(m.config, ap).Radios {
			if r.AP == slot.AP && r.Radio == slot.Radio {
				before[slot] = r
			}
		}
	}
	next.RegionRadios = cloneRegionRadios(next.RegionRadios)
	for i, state := range next.RegionRadios {
		edit, found := next.regionRFEdits[radioSlot{state.AP, state.Radio}]
		ap, known := m.known[state.AP]
		if !found || !known || state.EntryID != ap.EntryID {
			continue
		}
		if state.Baseline != regionRadioBaseline(m.config, ap, state.Radio) {
			// An earlier independent RF/Mesh input already replaced these
			// facts. Rebasing an OFF edit must not revive an obsolete row.
			state.Common, state.Enabled = false, nil
		}
		if edit.Common {
			state.Common = false
		}
		if edit.Enabled {
			state.Enabled = nil
		}
		state.Baseline = regionRadioBaseline(next, ap, state.Radio)
		next.RegionRadios[i] = state
	}
	changed := false
	for slot, old := range before {
		for _, r := range effectiveRadioConfig(next, m.known[slot.AP]).Radios {
			if r.AP == slot.AP && r.Radio == slot.Radio && !reflect.DeepEqual(old, r) {
				changed = true
			}
		}
	}
	next.regionRFEdits = nil
	return next, changed
}

type regionWLANObserver struct {
	ap     cweng.APStatus
	flight *wlanPacketFlight
	ticket *cweng.CommandTicket
}

type regionMeshOrder struct {
	Children map[string][]string
	Parent   map[string]string
	Entries  map[string]uint32
	Versions map[string]uint64
}

// Mesh DB initialization inserts CAPs first, then REs in AP group/member
// order. Later Join of an existing ID does not relink it; a PAP move appends
// to the new parent's list. Mesh foreach uses that list in preorder, not IDs.
func (m *Manager) syncRegionMeshOrderLocked() {
	if m.regionMeshOrder == nil {
		m.regionMeshOrder = &regionMeshOrder{Children: map[string][]string{}, Parent: map[string]string{}, Entries: map[string]uint32{}, Versions: map[string]uint64{}}
	}
	// Read current PAP facts at the business callback boundary. A topology
	// report need not wait for inventory polling before changing traversal.
	orphans := map[string]bool{}
	for _, fact := range m.engine.MeshTopologySnapshot() {
		ap, ok := m.known[fact.ID]
		if !ok || ap.EntryID != fact.EntryID || !ap.ConnectedAt.Equal(fact.ConnectedAt) || ap.MeshParent != fact.MeshParent {
			continue
		}
		if fact.MeshPAP == "" && ap.VapParent != "" {
			// A Join 0x8c wireless parent survives startup until the native
			// mesh DB publishes a newer physical-uplink fact.
			ap.MeshPAP, ap.MeshPAPKnown = ap.VapParent, true
		} else {
			ap.MeshPAP, ap.MeshPAPKnown, ap.MeshPAPVersion = fact.MeshPAP, fact.MeshPAPKnown, fact.MeshPAPVersion
		}
		// Leave lifecycle-owned MeshOrphan untouched: consuming that
		// transition here would hide the later RF-freeze callback.
		orphans[ap.ID] = fact.MeshOrphan
		m.known[fact.ID] = ap
	}
	s := m.regionMeshOrder
	parentOf := func(ap cweng.APStatus) string {
		role := roamingRole(ap)
		orphan := ap.MeshOrphan
		if current, known := orphans[ap.ID]; known {
			orphan = current
		}
		if role != 4 && role != 5 && role != 6 && role != 8 || orphan {
			return ""
		}
		parent := ap.MeshParent
		if ap.MeshPAPKnown {
			parent = ap.MeshPAP
		}
		if _, ok := m.known[parent]; !ok {
			return ""
		}
		return parent
	}
	for id, parent := range s.Parent {
		ap, ok := m.known[id]
		if !ok || parentOf(ap) != parent || s.Entries[id] != ap.EntryID || s.Versions[id] != ap.MeshPAPVersion {
			s.Children[parent] = slices.DeleteFunc(slices.Clone(s.Children[parent]), func(v string) bool { return v == id })
			delete(s.Parent, id)
			delete(s.Entries, id)
			delete(s.Versions, id)
		}
	}
	m.syncAPTraversalLocked(m.config, false)
	var pending []cweng.APStatus
	for _, group := range m.apTraversal.Groups {
		for _, id := range m.apTraversal.Members[group] {
			ap := m.known[id]
			parent := parentOf(ap)
			if parent == "" {
				continue
			}
			if _, exists := s.Parent[id]; exists {
				continue
			}
			pending = append(pending, ap)
		}
	}
	// Several PAP changes may arrive between business callbacks, including
	// move-away-and-back. Replay insertion order rather than group/ID order.
	sort.SliceStable(pending, func(i, j int) bool { return pending[i].MeshPAPVersion < pending[j].MeshPAPVersion })
	for _, ap := range pending {
		parent := parentOf(ap)
		s.Parent[ap.ID], s.Entries[ap.ID], s.Versions[ap.ID] = parent, ap.EntryID, ap.MeshPAPVersion
		s.Children[parent] = append(s.Children[parent], ap.ID)
	}
}

func (m *Manager) submitRegionEditLocked(previous Config, ap cweng.APStatus) ([]*runtimeControlDelivery, []regionWLANObserver) {
	before, e1 := desiredAPOptions(previous, ap)
	after, e2 := desiredAPOptions(m.config, ap)
	if e1 != nil || e2 != nil || after.RegionCode == nil || before.RegionCode != nil && *before.RegionCode == *after.RegionCode {
		return nil, nil
	}
	state := m.nativeRegionLocked(ap)
	if state == nil || state.Region == 255 {
		return nil, nil
	}
	d, o, err := m.setRegionLocked(ap, *after.RegionCode, map[string]bool{})
	if err != nil {
		m.event("ap.region_edit_failed", "ap_id", ap.ID, "error", err.Error())
	}
	return d, o
}

func (m *Manager) seedRegionDBLocked(cfg *Config) {
	for id, ap := range m.known {
		if r, ok := cfg.APRegionDB[id]; ok && r.EntryID == ap.EntryID {
			continue
		}
		state := m.identities[id].NativeChecksum
		if state == nil {
			continue
		}
		if cfg.APRegionDB == nil {
			cfg.APRegionDB = map[string]APRegionRecord{}
		}
		cfg.APRegionDB[id] = APRegionRecord{EntryID: ap.EntryID, Region: state.Region}
	}
}

func (m *Manager) nativeRegionLocked(ap cweng.APStatus) *NativeAPChecksumState {
	state := m.regionForConfigLocked(ap, m.config)
	if state == nil {
		if row, ok := m.config.APRegionDB[ap.ID]; ok && row.EntryID == ap.EntryID {
			return &NativeAPChecksumState{Region: row.Region}
		}
	}
	return state
}

func (m *Manager) regionForConfigLocked(ap cweng.APStatus, cfg Config) *NativeAPChecksumState {
	state := clonePtr(m.identities[ap.ID].NativeChecksum)
	// A region fact does not establish the separate SSID-MLO DB byte.
	if state == nil {
		return nil
	}
	if row, ok := cfg.APRegionDB[ap.ID]; ok && row.EntryID == ap.EntryID {
		state.Region = row.Region
	}
	return state
}

func validateRegionDB(cfg Config) error {
	for id, row := range cfg.APRegionDB {
		if id == "" || row.EntryID >= 0xffff {
			return fmt.Errorf("AP 区域 DB 身份无效")
		}
	}
	seen := map[radioSlot]bool{}
	for _, row := range cfg.RegionRadios {
		key := radioSlot{row.AP, row.Radio}
		if row.AP == "" || row.Radio == 0 || row.Radio > 31 || row.EntryID >= 0xffff || len(row.Baseline) != 64 || row.Common && (row.Channel < -1 || row.Channel > 233 || row.Bandwidth < 0 || row.Bandwidth > 6) || seen[key] {
			return fmt.Errorf("AP 区域射频 DB 无效或重复")
		}
		seen[key] = true
	}
	return nil
}

func (m *Manager) writeRegionDBLocked(ap cweng.APStatus, value uint8) {
	m.config.APRegionDB = cloneMap(m.config.APRegionDB)
	m.config.APRegionDB[ap.ID] = APRegionRecord{EntryID: ap.EntryID, Region: value}
	m.event("ap.region_db_set", "ap_id", ap.ID, "region", value)
}

// Existing master paths also retain an inventory mirror. Config writers own
// only Manager.mu; they must not invert the inventory -> Manager lock order.
func (m *Manager) persistRegionDBMirrorLocked(ap cweng.APStatus, region uint8) {
	if old, ok := m.config.APRegionDB[ap.ID]; ok && old.EntryID == ap.EntryID && old.Region != region {
		m.writeRegionDBLocked(ap, region)
		if err := atomicJSON(m.path, m.config); err != nil {
			m.event("ap.region_db_persist_failed", "ap_id", ap.ID, "error", err.Error())
		}
	}
}

// V4@532bac searches table0 without checking feature/status/current BW.
// Matching channel chooses auto2 iff bit0 is set, otherwise fixed0; no
// matching row chooses native channel-1 and BW2. Control defaults are unused.
func regionRadioTarget(ap cweng.APStatus, radio, region uint8, channel int) (int, int, bool) {
	p := ap.RadioLinkage
	if p == nil || len(p.Rows) == 0 {
		return channel, 0, false
	}
	for _, row := range p.Rows {
		if row.TableMask&1 == 0 || region != 255 && len(row.Regions) > 0 && !hasInt(row.Regions, int(region)) {
			continue
		}
		for _, member := range row.Radios {
			// The native fixed51-word vector is zero padded, and the scan
			// includes that padding even when AP reported fewer channels.
			if member.Radio != radio || !hasInt(member.Channels, channel) && !(channel == 0 && len(member.Channels) < 51) {
				continue
			}
			bw := 0
			if hasInt(member.Bandwidths, 0) {
				bw = 2
			}
			return channel, bw, true
		}
	}
	return -1, 2, true
}

func regionSupports160(ap cweng.APStatus, region uint8) bool {
	if ap.RadioLinkage == nil || region == 255 {
		return false
	}
	for _, row := range ap.RadioLinkage.Rows {
		if row.TableMask&1 == 0 || len(row.Regions) > 0 && !hasInt(row.Regions, int(region)) {
			continue
		}
		for _, member := range row.Radios {
			if member.Radio == 3 && hasInt(member.Bandwidths, 5) {
				return true
			}
		}
	}
	return false
}

func regionRadioBaseline(cfg Config, ap cweng.APStatus, radio uint8) string {
	cfg.regionRFSkipAP = ap.ID
	for _, r := range effectiveRadioConfig(cfg, ap).Radios {
		if r.AP == ap.ID && r.Radio == radio {
			return meshCommonBaseline(r)
		}
	}
	return ""
}

func retainedRegionRadio(cfg Config, ap cweng.APStatus, r RadioSetting) RadioSetting {
	for _, row := range cfg.RegionRadios {
		if row.AP != ap.ID || row.EntryID != ap.EntryID || row.Radio != r.Radio || row.Baseline != meshCommonBaseline(r) {
			continue
		}
		r = cloneRadio(r)
		if row.Enabled != nil {
			r.Enabled = clonePtr(row.Enabled)
		}
		if !row.Common {
			break
		}
		ch := row.Channel
		if ch < 0 {
			ch = 0
		}
		r.Channel = &ch
		setNativeRFChannel(&r, row.Channel)
		r.NativeRF.put(10, byte(row.Bandwidth))
		if r.Advanced != nil {
			r.Advanced.Bandwidth = row.Bandwidth
		}
		if r.Bandwidth != nil {
			*r.Bandwidth = row.Bandwidth
		}
		break
	}
	return r
}

func (m *Manager) retainRegionRadioLocked(ap cweng.APStatus, r RadioSetting, channel, bw int) {
	r = cloneRadio(r)
	ch := channel
	if ch < 0 {
		ch = 0
	}
	r.Channel = &ch
	setNativeRFChannel(&r, channel)
	r.NativeRF.put(10, byte(bw))
	if r.Advanced != nil {
		r.Advanced.Bandwidth = bw
	}
	if r.Bandwidth != nil {
		*r.Bandwidth = bw
	}
	state := RegionRadioState{AP: ap.ID, Radio: r.Radio, EntryID: ap.EntryID, Channel: channel, Bandwidth: bw, Common: true}
	for _, old := range m.config.RegionRadios {
		if old.AP == ap.ID && old.Radio == r.Radio && old.EntryID == ap.EntryID && old.Baseline == regionRadioBaseline(m.config, ap, r.Radio) {
			state.Enabled = clonePtr(old.Enabled)
			break
		}
	}
	m.retainRegionRadioValueLocked(ap, r, state)
}

func (m *Manager) retainRegionRadioValueLocked(ap cweng.APStatus, r RadioSetting, state RegionRadioState) {
	state.Baseline = regionRadioBaseline(m.config, ap, r.Radio)
	rows := append([]RegionRadioState(nil), m.config.RegionRadios...)
	found := false
	for i, old := range rows {
		if old.AP == ap.ID && old.Radio == r.Radio {
			rows[i] = state
			found = true
			break
		}
	}
	if !found {
		rows = append(rows, state)
	}
	m.config.RegionRadios = rows
	m.supersedeRadioMasterLocked(ap, r.Radio)
	delete(m.radioFlights, radioSlot{ap.ID, r.Radio})
	wire := r
	for _, live := range effectiveRadioConfig(m.config, ap).Radios {
		if live.AP == ap.ID && live.Radio == r.Radio {
			wire = live
			break
		}
	}
	wire.Frequency = nil
	m.applied[fmt.Sprintf("%s/radio:%d", ap.ID, r.Radio)] = configurationKey(wire, ap.ConnectedAt)
}

// rdmngr_rf_state_set queues SQL status-only update AFTER an accepted send
// and its RD callbacks. Its earlier enable write, and region common writes,
// remain in RAM on sender failure. Never copy the whole effective RF row to
// durable configuration here: that would accidentally save inherited/common
// bytes which this native SQL message does not update.
func (m *Manager) persistRegionEnabledLocked(ap cweng.APStatus, radio uint8) {
	m.config.Radios = slices.Clone(m.config.Radios)
	found := false
	for i, r := range m.config.Radios {
		if r.AP == ap.ID && r.Radio == radio {
			r = cloneRadio(r)
			r.Enabled = new(bool)
			*r.Enabled = true
			m.config.Radios[i], found = r, true
			break
		}
	}
	if !found {
		on := true
		m.config.Radios = append(m.config.Radios, RadioSetting{AP: ap.ID, Radio: radio, Enabled: &on})
	}
	rows := slices.Clone(m.config.RegionRadios)
	for i := range rows {
		if rows[i].AP == ap.ID && rows[i].Radio == radio && rows[i].EntryID == ap.EntryID {
			rows[i].Baseline = regionRadioBaseline(m.config, ap, radio)
		}
	}
	m.config.RegionRadios = rows
	if err := atomicJSON(m.path, m.config); err != nil {
		m.event("ap.region_rf_status_persist_failed", "ap_id", ap.ID, "radio", radio, "error", err.Error())
	}
}

// The region RF coordinator attempts two RF operations and emits only the
// RD-enable callback after BOTH submissions. It never emits RD-disable, and
// still commits channel/BW after a sender failure. ACKs are observations.
func (m *Manager) regionRFLinkageLocked(ap cweng.APStatus, region uint8, radios []RadioSetting) ([]*runtimeControlDelivery, []regionWLANObserver) {
	var deliveries []*runtimeControlDelivery
	var observers []regionWLANObserver
	for _, r := range radios {
		if r.AP != ap.ID {
			continue
		}
		channel, bw, ok := regionRadioTarget(ap, r.Radio, region, nativeRFChannel(r))
		var capability cweng.RadioCapability
		for _, c := range ap.Capabilities {
			if c.RadioID == r.Radio {
				capability = c
				break
			}
		}
		if !ok || channel == nativeRFChannel(r) && bw == linkageBandwidth(r, capability) {
			continue
		}
		enabled := r.Enabled == nil || *r.Enabled
		op := m.radioOperationLocked(ap, r.Radio, enabled)
		op.Reinit, op.Operation = true, 2
		command := cloneRadio(r)
		ch := channel
		if ch < 0 {
			ch = 0
		}
		command.Channel = &ch
		setNativeRFChannel(&command, channel)
		if command.Advanced != nil {
			command.Advanced.Bandwidth = bw
		}
		if command.Bandwidth != nil {
			*command.Bandwidth = bw
		}
		accepted := true
		for attempt := 0; attempt < 2; attempt++ {
			if !ap.ConfigurationActive() || !ledMasterLink(ap) || !runtimeControlRecipient(ap) {
				continue
			}
			code := op.prepare(enabled)
			on := code == 1
			if code != 1 && code != 2 {
				accepted = false
				break
			}
			els := radioElements(RadioSetting{Radio: r.Radio, Enabled: &on})
			if on {
				command.Enabled = &on
				els = advancedRadioElements(command, ap, capability, effectiveRatePolicy(m.config, ap))
			}
			d, err := m.queueRegionControlLocked(ap, fmt.Sprintf("region-radio:%d:%d", r.Radio, code), els)
			deliveries = append(deliveries, d)
			if err != nil {
				accepted = false
				break
			}
			op.accepted(code)
		}
		if accepted {
			d, o := m.regionMeshEnableLocked(ap, r.Radio)
			deliveries = append(deliveries, d...)
			observers = append(observers, o...)
			if f, t := m.radioWLANCallbackLocked(context.Background(), ap, r.Radio, true); t != nil {
				observers = append(observers, regionWLANObserver{ap, f, t})
			}
			if !ap.ConfigurationActive() {
				m.replaceActiveChecksumSourceLocked(ap.ID)
				m.requestWLANChecksumTimerLocked(ap)
			}
			m.event("ap.region_rd_enable", "ap_id", ap.ID, "radio", r.Radio)
		}
		m.retainRegionRadioLocked(ap, r, channel, bw)
	}
	m.engine.SetModelRegion160(ap, regionSupports160(ap, region))
	for id, known := range m.known {
		m.known[id] = m.engine.RegionRFModelView(known)
	}
	return deliveries, observers
}

// Mesh's priority1 RD-enable listener runs before WLAN/statistics. The
// original region coordinator emits this event even for an OFF-configured
// CAP radio, so its previously disabled RE radios can become enabled here.
func (m *Manager) regionMeshEnableLocked(parent cweng.APStatus, radio uint8) ([]*runtimeControlDelivery, []regionWLANObserver) {
	role := roamingRole(parent)
	if role < 1 || role > 3 {
		return nil, nil
	}
	var deliveries []*runtimeControlDelivery
	var observers []regionWLANObserver
	for _, child := range m.regionDescendantsLocked(parent.ID) {
		cfg := effectiveRadioConfig(m.config, child)
		for _, r := range cfg.Radios {
			if r.AP != child.ID || r.Enabled == nil || *r.Enabled {
				continue
			}
			var capability cweng.RadioCapability
			for _, c := range child.Capabilities {
				if c.RadioID == r.Radio {
					capability = c
					break
				}
			}
			if meshParentRadio(capability, parent, child) != radio {
				continue
			}
			op := m.radioOperationLocked(child, r.Radio, false)
			on := true
			r = cloneRadio(r)
			r.Enabled = &on
			state := RegionRadioState{AP: child.ID, Radio: r.Radio, EntryID: child.EntryID, Enabled: &on}
			for _, old := range m.config.RegionRadios {
				if old.AP == child.ID && old.Radio == r.Radio && old.EntryID == child.EntryID && old.Baseline == regionRadioBaseline(m.config, child, r.Radio) {
					state = old
					state.Enabled = &on
					break
				}
			}
			m.retainRegionRadioValueLocked(child, r, state)
			m.replaceActiveChecksumSourceLocked(child.ID)
			m.dirtyAPLocked(child.ID)
			key := child.ID + fmt.Sprintf("/region-mesh-enable:%d", r.Radio)
			if _, _, err := m.checksumMarkerLocked(child, effectiveRadioConfig(m.config, child), m.config, m.batchRevision[child.ID]); err != nil {
				m.status[key] = ApplyStatus{AP: child.ID, Service: "region-mesh-enable", State: "blocked", Error: err.Error(), At: time.Now()}
				continue
			}
			accepted := true
			if child.ConfigurationActive() && ledMasterLink(child) && runtimeControlRecipient(child) {
				code := op.prepare(true)
				if code != 1 && code != 2 {
					m.status[key] = ApplyStatus{AP: child.ID, Service: "region-mesh-enable", State: "blocked", Error: fmt.Sprintf("native RF operation %d cannot construct a packet", code), At: time.Now()}
					continue
				}
				active := code == 1
				command := r
				command.Enabled = &active
				els := radioElements(RadioSetting{Radio: r.Radio, Enabled: &active})
				if active {
					els = advancedRadioElements(command, child, capability, effectiveRatePolicy(m.config, child))
				}
				d, err := m.queueRegionControlLocked(child, fmt.Sprintf("region-mesh-enable:%d", r.Radio), els)
				deliveries = append(deliveries, d)
				accepted = err == nil
				if accepted {
					op.accepted(code)
				}
			}
			if accepted {
				if f, t := m.radioWLANCallbackLocked(context.Background(), child, r.Radio, true); t != nil {
					observers = append(observers, regionWLANObserver{child, f, t})
				}
				if !child.ConfigurationActive() {
					m.replaceActiveChecksumSourceLocked(child.ID)
					m.requestWLANChecksumTimerLocked(child)
				}
				m.persistRegionEnabledLocked(child, r.Radio)
			}
		}
	}
	return deliveries, observers
}

func (m *Manager) queueRegionControlLocked(ap cweng.APStatus, kind string, elements []capwap.Element) (*runtimeControlDelivery, error) {
	key := ap.ID + "/" + kind
	f := &runtimeControlSubmission{AP: ap, NativeGlobal: true, Version: configurationKey(time.Now(), ap.ConnectedAt)}
	if m.runtimeControls == nil {
		m.runtimeControls = map[string]*runtimeControlSubmission{}
	}
	m.runtimeControls[key], m.applied[key] = f, f.Version
	ticket, err := m.engine.QueueAP(context.Background(), ap, 7, elements)
	state := ApplyStatus{AP: ap.ID, Service: kind, State: "applying", At: time.Now()}
	if err != nil {
		f.QueueError = err
		state.State, state.Error = "blocked", err.Error()
		m.status[key] = state
		return nil, err
	}
	f.Submitted, f.Pending = true, 1
	m.status[key] = state
	return &runtimeControlDelivery{Flight: f, Kind: kind, Ticket: ticket}, nil
}

func (m *Manager) regionDescendantsLocked(parent string) []cweng.APStatus {
	m.syncRegionMeshOrderLocked()
	var out []cweng.APStatus
	seen := map[string]bool{parent: true}
	var walk func(string)
	walk = func(id string) {
		for _, child := range m.regionMeshOrder.Children[id] {
			ap, exists := m.known[child]
			if !exists || seen[ap.ID] {
				continue
			}
			seen[ap.ID] = true
			out = append(out, ap)
			walk(ap.ID)
		}
	}
	walk(parent)
	return out
}

func (m *Manager) setRegionLocked(ap cweng.APStatus, region uint8, active map[string]bool) ([]*runtimeControlDelivery, []regionWLANObserver, error) {
	state := m.nativeRegionLocked(ap)
	if state == nil || state.Region == region || active[ap.ID] {
		return nil, nil, nil
	}
	active[ap.ID] = true
	defer delete(active, ap.ID)
	radios := effectiveRadioConfig(m.config, ap).Radios
	m.writeRegionDBLocked(ap, region)
	deliveries, observers := m.regionRFLinkageLocked(ap, region, radios)
	if ap.ConfigurationActive() && ledMasterLink(ap) && ap.HasCapability(65) {
		d, err := m.queueRegionControlLocked(ap, "region-edit", []capwap.Element{privateSetting(0x98, []byte{region})})
		deliveries = append(deliveries, d)
		if err != nil {
			return deliveries, observers, err
		}
	}
	if role := roamingRole(ap); role >= 1 && role <= 3 {
		for _, child := range m.regionDescendantsLocked(ap.ID) {
			if !child.HasCapability(65) {
				continue
			}
			next := region
			if !m.engine.ModelSupportsRegion(child, next) {
				next = 0
			}
			d, o, _ := m.setRegionLocked(child, next, active)
			deliveries = append(deliveries, d...)
			observers = append(observers, o...)
		}
	}
	m.replaceActiveChecksumSourceLocked(ap.ID)
	m.dirtyAPLocked(ap.ID)
	if _, _, err := m.checksumMarkerLocked(ap, effectiveRadioConfig(m.config, ap), m.config, m.batchRevision[ap.ID]); err != nil {
		return deliveries, observers, err
	}
	m.requestChecksumTimerLocked(ap)
	m.event("ap.region_checksum_requested", "ap_id", ap.ID, "region", region)
	return deliveries, observers, nil
}
