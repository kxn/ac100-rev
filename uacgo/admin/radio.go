package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type RadioSetting struct {
	NativeRF *NativeRFState `json:"native_rf_state,omitempty"`

	AP         string         `json:"ap_id"`
	Radio      uint8          `json:"radio_id"`
	Frequency  *int           `json:"frequency_band,omitempty"` // native freq_band: 0=2.4 GHz, 1=5 GHz
	Enabled    *bool          `json:"enabled,omitempty"`
	Channel    *int           `json:"channel,omitempty"`
	Bandwidth  *int           `json:"bandwidth,omitempty"`
	Power      *int           `json:"power_dbm,omitempty"`
	PowerLevel *int           `json:"power_level,omitempty"`
	Advanced   *RadioAdvanced `json:"advanced,omitempty"`
}

func radioElements(r RadioSetting) []capwap.Element {
	var out []capwap.Element
	if r.Enabled != nil {
		state := byte(2)
		if *r.Enabled {
			state = 1
		}
		out = append(out, capwap.Element{Type: 0x1f, Value: []byte{r.Radio, state}})
	}
	// Matched V6 baseline frames 66/68 and 112/132. The 8-byte DSSS form
	// leaves optional bandwidth/EDCA extension fields at vendor sentinels.
	if r.Channel != nil {
		out = append(out, capwap.Element{Type: 0x404, Value: []byte{r.Radio, 0, byte(*r.Channel), 2, 0, 0, 0, 0}})
	}
	if r.Power != nil {
		out = append(out, capwap.Element{Type: 0x411, Value: []byte{r.Radio, 0, byte(*r.Power >> 8), byte(*r.Power)}})
	}
	return out
}
func reportingControl(cfg Config, ap string) capwap.PrivStatisticsControl {
	// stats_db_ctl_rssi_update uses the shortest enabled RSSI consumer interval,
	// capped at 120 seconds. The other two statistics streams remain enabled.
	p := capwap.PrivStatisticsControl{A: 1, C: 1, D: 120, E: 120, F: 120}
	s := defaultRoamSettings()
	if cfg.Mobility != nil {
		s = cfg.Mobility.Default
	}
	if cfg.Mobility != nil && s.Statistics {
		p.B = 1
		if s.StatisticsInterval > 0 {
			p.E = uint16(min(120, s.StatisticsInterval))
		}
	}
	return p
}

func (m *Manager) statisticsControl() capwap.PrivStatisticsControl {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reportingDatabaseLocked()
}

// The RSSI consumer registration is evaluated at process initialization.
// ac_roam SET and new master callbacks do not recalculate stats_ctl.
func (m *Manager) reportingDatabaseLocked() capwap.PrivStatisticsControl {
	if m.statisticsDB == nil {
		control := reportingControl(m.config, "")
		m.statisticsDB = &control
	}
	return *m.statisticsDB
}

func (m *Manager) applyReporting(ctx context.Context, ap cweng.APStatus, cfg Config) {
	// _stats_ctl_pkt_send_cb selects role0..4/6/8 and general capability24.
	if !ap.HasCapability(24) || !runtimeControlRecipient(ap) {
		return
	}
	m.mu.Lock()
	value := m.reportingDatabaseLocked().AssembleValue()
	m.mu.Unlock()
	m.submitRuntimeControl(ctx, ap, "reporting", value, []capwap.Element{privateSetting(0x55, value)})
}

// A native RF submission is consumed at queue acceptance. ACKs diagnose the
// accepted OFF/ON sequence; they do not create recovery packets or DB retries.
type radioSubmission struct {
	AP         cweng.APStatus
	Generation uint64
	Version    string
	Pending    int
	Error      error
	Blocked    bool
	Skipped    bool
}

func (m *Manager) reconcileRadio(ctx context.Context, ap cweng.APStatus, r RadioSetting, cfg Config) {
	if ctx.Err() != nil {
		return
	}
	var capability cweng.RadioCapability
	found := false
	for _, c := range ap.Capabilities {
		if c.RadioID == r.Radio {
			capability, found = c, true
			break
		}
	}
	if !found {
		return
	} // Retained DB rows outside the current model are not producers.
	m.inventoryMu.Lock()
	m.mu.Lock()
	ctx, generation, current := m.masterPolicyContextLocked(ctx, ap)
	if !current || cfg.dispatchSnapshot && cfg.dispatchGeneration != m.configurationGeneration {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return
	}
	ctx = m.itemContext(context.WithoutCancel(ctx), fmt.Sprintf("radio:%d", r.Radio))
	// A region edit keeps unrelated producer epochs. Resolve its current
	// RF row so an older snapshot cannot undo the channel/BW DB write.
	for _, row := range m.config.RegionRadios {
		if row.AP == ap.ID && row.EntryID == ap.EntryID && row.Radio == r.Radio {
			for _, live := range effectiveRadioConfig(m.config, ap).Radios {
				if live.AP == ap.ID && live.Radio == r.Radio {
					r = live
					break
				}
			}
			break
		}
	}
	key := ap.ID + "/radio:" + strconv.Itoa(int(r.Radio))
	wire := r
	wire.Frequency = nil
	version := configurationKey(wire, ap.ConnectedAt)
	if m.reuseRadioMasterLocked(ap, r.Radio, version, generation) {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return
	}
	previousFlight := m.radioFlights[radioSlot{ap.ID, r.Radio}]
	if m.applied[key] == version || previousFlight != nil && previousFlight.Version == version && previousFlight.Generation == generation && previousFlight.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return
	}
	m.supersedeRadioMasterLocked(ap, r.Radio)
	delete(m.applied, key)
	flight := &radioSubmission{AP: ap, Generation: generation, Version: version}
	if m.radioFlights == nil {
		m.radioFlights = map[radioSlot]*radioSubmission{}
	}
	m.radioFlights[radioSlot{ap.ID, r.Radio}] = flight
	m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(r.Radio)), State: "applying", At: time.Now()}
	var tickets []*cweng.CommandTicket
	var observers []rrmWLANObserver
	released, wlanCallback := false, false
	observeWLAN := func(enabled bool) {
		wlanCallback = true
		if f, ticket := m.radioWLANCallbackLocked(ctx, ap, r.Radio, enabled); ticket != nil {
			observers = append(observers, rrmWLANObserver{f, ticket})
		}
	}
	enabled := r.Enabled == nil || *r.Enabled
	operation := m.radioOperationLocked(ap, r.Radio, enabled)
	queue := func(elements []capwap.Element, code uint8) bool {
		if actual := operation.prepare(enabled); actual != code {
			flight.Error = fmt.Errorf("native RF operation %d cannot construct operation %d", actual, code)
			flight.Blocked = true
			return false
		}
		ticket, err := m.engine.QueueAP(ctx, ap, 7, elements)
		if err != nil {
			flight.Error = errors.Join(flight.Error, err)
			flight.Blocked = true
			return false
		}
		operation.accepted(code)
		tickets = append(tickets, ticket)
		flight.Pending++
		return true
	}
	flight.Error = validateAdvanced(r, ap, capability)
	if flight.Error == nil {
		m.replaceActiveChecksumSourceLocked(ap.ID)
		m.dirtyAPLocked(ap.ID)
		// The original JCS producer updates the DB before submitting RF.
		// Only accepted RD callbacks request the later WLAN checksum timer.
		if ap.SupportsConfigurationChecksum() {
			_, _, flight.Error = m.checksumMarkerLocked(ap, cfg, m.config, m.batchRevision[ap.ID])
		}
	}
	if flight.Error != nil {
		flight.Blocked = true
	} else if r.Enabled != nil && !*r.Enabled {
		if queue(radioElements(RadioSetting{Radio: r.Radio, Enabled: r.Enabled}), 2) {
			released = true
			observeWLAN(false)
		}
	} else if r.Advanced != nil {
		operation.Reinit, operation.Operation = true, 2
		off, on := false, true
		if queue(radioElements(RadioSetting{Radio: r.Radio, Enabled: &off}), 2) {
			released = true
			observeWLAN(false)
			command := r
			command.Enabled = &on
			if queue(advancedRadioElements(command, ap, capability, effectiveRatePolicy(cfg, ap)), 1) {
				observeWLAN(true)
			}
		}
	} else {
		// Sparse legacy controls are explicit ON requests without a complete
		// native common record; preserve their existing wire projection.
		operation.Operation = 1
		if queue(advancedRadioElements(r, ap, capability, effectiveRatePolicy(cfg, ap)), 1) && r.Enabled != nil && *r.Enabled {
			observeWLAN(true)
		}
	}
	if len(tickets) > 0 {
		// These DB side effects belong to submission, never a late ACK.
		if !wlanCallback {
			for _, service := range m.config.Services {
				delete(m.applied, ap.ID+"/"+service.ID)
			}
		}
	}
	if flight.Blocked {
		m.applied[key] = version // This native submission failed and was consumed.
		m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(r.Radio)), State: "blocked", Error: flight.Error.Error(), At: time.Now()}
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if released {
		m.observeLocationDisabled(ap, r.Radio, 0, time.Now())
	}
	for _, observer := range observers {
		observer := observer
		observer.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, observer.flight, err) })
	}
	for _, ticket := range tickets {
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishRadioSubmission(r.Radio, flight, err) })
	}
}

func (m *Manager) finishRadioSubmission(radio uint8, flight *radioSubmission, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.radioFlights[radioSlot{flight.AP.ID, radio}] != flight {
		return
	}
	flight.Error = errors.Join(flight.Error, err)
	flight.Pending--
	if flight.Pending > 0 || !m.masterPolicyCurrentLocked(flight.AP, flight.Generation) {
		return
	}
	m.publishRadioSubmissionLocked(radio, flight)
	m.updateMasterRateStateLocked(m.radioMasters[flight.AP.ID])
	m.wakeConfiguration()
}

func radioSubmissionStatus(radio uint8, flight *radioSubmission) ApplyStatus {
	result := ApplyStatus{AP: flight.AP.ID, Service: "radio:" + strconv.Itoa(int(radio)), State: "acknowledged", At: time.Now()}
	if flight.Error != nil {
		result.State, result.Error = "failed", flight.Error.Error()
		if cweng.IsCommandRejection(flight.Error) {
			result.State = "rejected"
		}
	}
	if flight.Blocked {
		result.State = "blocked"
	}
	if flight.Skipped && flight.Error == nil {
		result.State = "not_applicable"
		result.Reason = "原厂 RF sender 未选择此角色的接收者"
	}
	return result
}

func (m *Manager) publishRadioSubmissionLocked(radio uint8, flight *radioSubmission) {
	key := flight.AP.ID + "/radio:" + strconv.Itoa(int(radio))
	m.applied[key], m.status[key] = flight.Version, radioSubmissionStatus(radio, flight)
}

func radioBatches(elements []capwap.Element) [][]capwap.Element {
	// The vendor sends the base radio parameters and every 0x25 extension in
	// one Config Update Request (cw_cfg_update_req_0074ede0.bin has 0x1f/0x406/
	// 0x411/0x416 plus two 0x25 envelopes). Each envelope still carries exactly
	// one private TLV; splitting it into a separate CAPWAP message was never
	// vendor behavior and could leave a radio half-applied.
	if len(elements) == 0 {
		return nil
	}
	return [][]capwap.Element{elements}
}

func (m *Manager) sendRadio(ctx context.Context, id string, elements []capwap.Element) error {
	for _, batch := range radioBatches(elements) {
		if _, err := m.engine.Request(ctx, id, 7, batch); err != nil {
			return err
		}
	}
	return nil
}
func (m *Manager) saveRadioHTTP(w http.ResponseWriter, req *http.Request) {
	var r RadioSetting
	req.Body = http.MaxBytesReader(w, req.Body, 16384)
	d := json.NewDecoder(req.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		jsonReply(w, 400, map[string]string{"error": "请求格式无效"})
		return
	}
	// _uac_rdmngr_jcs_modify's OFF branch ignores all common-parameter
	// edits, including frequency, before closing the retained RD record.
	off := r.Enabled != nil && !*r.Enabled
	if off {
		r = RadioSetting{AP: r.AP, Radio: r.Radio, Enabled: r.Enabled}
	}
	manualChannel := r.Channel != nil
	manualAdvanced := r.Advanced != nil
	requestedAdvanced := r.Advanced
	manualLinkage := !off && (manualChannel || r.Advanced != nil || r.Enabled != nil || r.Bandwidth != nil)
	_ = m.APs()
	m.mu.Lock()
	defer m.mu.Unlock()
	selectedAP, exists := m.known[r.AP]
	var capability *cweng.RadioCapability
	for _, c := range selectedAP.Capabilities {
		if c.RadioID == r.Radio {
			copy := c
			capability = &copy
		}
	}
	if !exists || capability == nil {
		jsonReply(w, 400, map[string]string{"error": "该 AP 尚未上报对应射频能力"})
		return
	}
	frequencyChanged := false
	if r.Frequency != nil {
		if *r.Frequency < 0 || *r.Frequency > 1 {
			jsonReply(w, 400, map[string]string{"error": "频段必须为 0（2.4 GHz）或 1（5 GHz）"})
			return
		}
		frequencyChanged = radioBandCode(capability.Band) != *r.Frequency
		band := []string{"2.4 GHz", "5 GHz"}[*r.Frequency]
		var ok bool
		selectedAP, ok = selectedAP.WithRadioBand(r.Radio, band)
		if !ok {
			jsonReply(w, 400, map[string]string{"error": "该射频未提供所选频段能力"})
			return
		}
		for _, c := range selectedAP.Capabilities {
			if c.RadioID == r.Radio {
				copy := c
				capability = &copy
			}
		}
	}
	manualLinkage = manualLinkage || frequencyChanged
	if r.PowerLevel != nil {
		if *r.PowerLevel < 1 || *r.PowerLevel > 10 {
			jsonReply(w, 400, map[string]string{"error": "功率等级为 1–10"})
			return
		}
		p := levelPower(*r.PowerLevel, *capability)
		r.Power = &p
	}

	if r.Power != nil && (*r.Power < capability.MinPower || *r.Power > capability.MaxPower) {
		jsonReply(w, 400, map[string]string{"error": fmt.Sprintf("设备上报的功率范围为 %d–%d dBm", capability.MinPower, capability.MaxPower)})
		return
	}
	if r.Frequency == nil && r.Channel == nil && r.Power == nil && r.Enabled == nil && r.Advanced == nil && r.Bandwidth == nil {
		jsonReply(w, 400, map[string]string{"error": "没有需要修改的设置"})
		return
	}
	if r.Advanced != nil {
		a := *r.Advanced
		a.NativeAXState = nil
		r.Advanced = &a
	}
	next := m.config
	next.Version++
	next.regionRFEdits = map[radioSlot]regionRFEdit{{r.AP, r.Radio}: {Common: !off, Enabled: r.Enabled != nil}}
	next.Radios = append([]RadioSetting{}, m.config.Radios...)
	idx := -1
	var previous RadioSetting
	for i, x := range next.Radios {
		if x.AP == r.AP && x.Radio == r.Radio {
			idx, previous = i, x
			break
		}
	}
	if frequencyChanged {
		// init_comPara keeps the old enable state, then the JCS payload
		// overlays the new band's defaults. Never merge old common fields
		// such as channel/mode/client limit back across a frequency change.
		for _, old := range effectiveRadioConfigBase(m.config, m.known[r.AP]).Radios {
			if old.AP == r.AP && old.Radio == r.Radio {
				previous = old
			}
		}
		previous = retainedRSSIRadio(m.config, r.AP, previous)
		enabled := previous.Enabled == nil || *previous.Enabled
		r = mergeRadio(modelResetRadio(selectedAP, *capability, enabled, previous), r)
	} else {
		r = mergeRadio(previous, r)
	}
	if manualChannel {
		channel := *r.Channel
		if channel == 0 {
			channel = -1
		}
		setNativeRFChannel(&r, channel)
	}
	validation := r
	if manualAdvanced {
		validation.NativeRF = nil // Retained DB preferences do not authorize a new unsupported edit.
	}
	if err := validateAdvanced(validation, selectedAP, *capability); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if usesV4Modes(next) && !off {
		region := uint8(255)
		if state := m.nativeRegionLocked(selectedAP); state != nil {
			region = state.Region
		}
		if err := validateV4RRSTChannel(r, selectedAP, region); err != nil {
			jsonReply(w, 400, map[string]string{"error": err.Error()})
			return
		}
	} else if manualLinkage {
		r = normalizeLinkageRadio(r, *capability, next, selectedAP)
	}
	if idx < 0 {
		next.Radios = append(next.Radios, r)
	} else {
		next.Radios[idx] = r
	}
	if manualLinkage && r.Channel != nil {
		channel := hdapEditedChannel(selectedAP, *r.Channel)
		r.Channel = &channel
		putLinkedRadio(&next, r)
	}
	if err := func() error {
		if manualLinkage {
			return planRadioLinkage(&next, selectedAP, r.Radio)
		}
		return nil
	}(); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}

	if manualAdvanced {
		markManualEDCA(&next, r.AP, r.Radio, requestedAdvanced)
	}
	if err := m.persistConfigLocked(next, managementUser); err != nil {
		jsonReply(w, 500, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 202, map[string]string{"status": "saved"})
}

// Disabling a radio can remove its AP-side VAPs. Preserve assigned WLAN
// slots while disabled; every subsequent radio change invalidates service
// application keys so enabling rebuilds the service before the batch commit.
func radioDisabled(cfg Config, ap string, radio uint8) bool {
	if peer, ok := cfg.meshInventory[ap]; ok && peer.MeshParent != "" {
		for _, r := range effectiveRadioConfig(cfg, peer).Radios {
			if r.AP == ap && r.Radio == radio && r.Enabled != nil {
				return !*r.Enabled
			}
		}
	}
	for _, r := range inheritedRadioSettings(cfg, ap) {
		if r.AP == ap && r.Radio == radio && r.Enabled != nil {
			return !*r.Enabled
		}
	}
	return false
}

// Original RD/WLAN DB callbacks follow successful queue submission, without
// waiting for the AP ACK. A failed submission must not release stations.
func (m *Manager) requestLocationDisable(ctx context.Context, ap cweng.APStatus, kind uint32, elements []capwap.Element, radio, wlan uint8) error {
	ctx, _, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return fmt.Errorf("AP master callback superseded")
	}
	ticket, err := m.queueMasterCommand(ctx, ap, kind, elements)
	if err != nil {
		return err
	}
	m.observeLocationDisabled(ap, radio, wlan, time.Now())
	if wlan == 0 {
		m.radioWLANCallback(ctx, ap, radio, false)
	}
	_, err = ticket.Wait(ctx)
	return err
}

// Legacy APs have no checksum receipt to order settlement after RF. Observe
// the accepted RF commands explicitly instead of reporting a fictitious ACK
// merely because the producer has returned.
// mu held.
func (m *Manager) legacyRadioCommitStateLocked(ap cweng.APStatus, cfg Config, generation uint64) *ApplyStatus {
	var failure *ApplyStatus
	pending := false
	for _, r := range cfg.Radios {
		if r.AP != ap.ID {
			continue
		}
		found := false
		for _, c := range ap.Capabilities {
			found = found || c.RadioID == r.Radio
		}
		if !found {
			continue
		}
		key := ap.ID + "/radio:" + strconv.Itoa(int(r.Radio))
		if flight := m.radioFlights[radioSlot{ap.ID, r.Radio}]; flight != nil && flight.Generation == generation && flight.AP.ConnectedAt.Equal(ap.ConnectedAt) {
			wire := r
			wire.Frequency = nil
			if flight.Version == configurationKey(wire, ap.ConnectedAt) {
				pending = pending || flight.Pending > 0
			}
		}
		st := m.status[key]
		if st.State == "applying" {
			for _, job := range m.rrmJobs {
				if submission := job.submissions[ap.ID]; submission != nil && submission.Generation == generation && submission.Connection.Equal(ap.ConnectedAt) && submission.Radios[r.Radio] == m.applied[key] && submission.Radios[r.Radio] != "" {
					pending = true
				}
			}
		}
		if st.State == "failed" || st.State == "rejected" || st.State == "blocked" {
			copy := st
			failure = &copy
		}
	}
	if pending {
		return &ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "queued", Reason: "等待已提交的 RF 命令响应", At: time.Now()}
	}
	if failure != nil {
		failure.AP, failure.Service, failure.At = ap.ID, "configuration-commit", time.Now()
	}
	return failure
}
