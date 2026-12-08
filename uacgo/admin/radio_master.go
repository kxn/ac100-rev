package admin

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"
	"uacgo/cweng"
)

type radioMasterWork struct {
	Setting              RadioSetting
	Capability           cweng.RadioCapability
	Rate                 RatePolicy
	Version              string
	Consumed, Superseded bool
	Flight               *radioSubmission
}

type radioMasterEvent struct {
	AP             cweng.APStatus
	Changed, Ready bool
	Order          []uint8
	Work           map[uint8]*radioMasterWork
	RateVersion    string
	RateTracked    bool
}

// OnMasterChecksum precedes OnMaster's AX-default writes. Capture the event
// now, and its RF snapshot at the end of that phase, before workers can wake.
func (m *Manager) planRadioMasterLocked(ap cweng.APStatus, changed bool) {
	if m.radioMasters == nil {
		m.radioMasters = map[string]*radioMasterEvent{}
	}
	m.radioMasters[ap.ID] = &radioMasterEvent{AP: ap, Changed: changed}
}

func (m *Manager) finalizeRadioMasterLocked(ap cweng.APStatus) {
	event := m.radioMasters[ap.ID]
	if event == nil || event.Ready || !event.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		return
	}
	cfg := effectiveRadioConfig(m.config, ap)
	event.Work = map[uint8]*radioMasterWork{}
	capabilities := append([]cweng.RadioCapability(nil), ap.Capabilities...)
	sort.Slice(capabilities, func(i, j int) bool { return capabilities[i].RadioID < capabilities[j].RadioID })
	for _, capability := range capabilities {
		for _, r := range cfg.Radios {
			if r.AP != ap.ID || r.Radio != capability.RadioID {
				continue
			}
			wire := r
			wire.Frequency = nil
			event.Work[r.Radio] = &radioMasterWork{Setting: cloneRadio(r), Capability: capability, Rate: effectiveRatePolicy(cfg, ap), Version: configurationKey(wire, ap.ConnectedAt)}
			event.Order = append(event.Order, r.Radio)
			if !event.Changed {
				m.radioOperationLocked(ap, r.Radio, r.Enabled == nil || *r.Enabled).matching(r.Enabled == nil || *r.Enabled)
				key := fmt.Sprintf("%s/radio:%d", ap.ID, r.Radio)
				delete(m.radioFlights, radioSlot{ap.ID, r.Radio}) // Old ACKs do not own this local state initialization.
				m.applied[key] = event.Work[r.Radio].Version
				m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(r.Radio)), State: "verified", Reason: "主控摘要一致，初始化本地 RF 操作状态", At: time.Now()}
			}
			break
		}
	}
	event.RateTracked = cfg.Rates != nil && serviceTargets(Service{APs: cfg.Rates.APs, Groups: cfg.Rates.Groups}, ap.ID, cfg) || m.policyOwners[ap.ID]["rates"]
	for _, work := range event.Work {
		if (work.Setting.Enabled == nil || *work.Setting.Enabled) && work.Setting.Advanced == nil {
			event.RateTracked = false
		}
	}
	event.RateVersion = configurationKey(effectiveRatePolicy(cfg, ap), ap.ConnectedAt)
	event.Ready = true
}

func (m *Manager) supersedeRadioMasterLocked(ap cweng.APStatus, radio uint8) {
	if event := m.radioMasters[ap.ID]; event != nil && event.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		if work := event.Work[radio]; work != nil {
			work.Superseded = true
		}
	}
}

// A consumed master event suppresses only its own snapshot. A later DB edit
// supersedes it permanently, including when that edit returns to old bytes.
func (m *Manager) reuseRadioMasterLocked(ap cweng.APStatus, radio uint8, version string, generation uint64) bool {
	event := m.radioMasters[ap.ID]
	if event == nil || !event.Ready || !event.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		return false
	}
	work := event.Work[radio]
	if work == nil || work.Superseded || !work.Consumed {
		return false
	}
	if work.Version != version {
		work.Superseded = true
		return false
	}
	if flight := work.Flight; flight != nil {
		if current := m.radioFlights[radioSlot{ap.ID, radio}]; current != nil && current != flight {
			work.Superseded = true
			return false
		}
		flight.Generation = generation
		m.radioFlights[radioSlot{ap.ID, radio}] = flight
		if flight.Pending == 0 {
			m.publishRadioSubmissionLocked(radio, flight)
		}
	}
	return true
}

// The master coordinator submits one existing RF operation per radio. It
// never requests JCS reinit or emits RD on/off callbacks; WLAN has its own
// later master callback. Keep the callback's snapshot ahead of newer edits.
func (m *Manager) submitMasterRadios(ctx context.Context, ap cweng.APStatus, cfg Config) {
	m.mu.Lock()
	ctx, generation, current := m.masterPolicyContextLocked(ctx, ap)
	if ctx.Err() != nil || !current || cfg.dispatchSnapshot && cfg.dispatchGeneration != m.configurationGeneration {
		m.mu.Unlock()
		return
	}
	event := m.radioMasters[ap.ID]
	if event != nil && !event.Ready {
		m.finalizeRadioMasterLocked(ap)
	}
	if event == nil || !event.Ready || !event.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		m.mu.Unlock()
		return
	}
	var tickets []*cweng.CommandTicket
	var flights []*radioSubmission
	var radios []uint8
	for _, radio := range event.Order {
		work := event.Work[radio]
		if work.Superseded {
			continue
		}
		if work.Consumed {
			m.reuseRadioMasterLocked(ap, radio, work.Version, generation)
			continue
		}
		work.Consumed = true
		if !event.Changed {
			continue
		}
		flight := &radioSubmission{AP: ap, Generation: generation, Version: work.Version}
		work.Flight = flight
		if m.radioFlights == nil {
			m.radioFlights = map[radioSlot]*radioSubmission{}
		}
		m.radioFlights[radioSlot{ap.ID, radio}] = flight
		delete(m.applied, fmt.Sprintf("%s/radio:%d", ap.ID, radio))
		role := roamingRole(ap)
		if role > 8 || (uint32(0x15f0000)&(1<<(uint32(role)+16))) == 0 {
			flight.Skipped = true // Original sender succeeds without a recipient, before touching RF ops.
			m.publishRadioSubmissionLocked(radio, flight)
			continue
		}
		r := work.Setting
		enabled := r.Enabled == nil || *r.Enabled
		operation := m.radioOperationLocked(ap, radio, enabled)
		code := operation.prepare(enabled)
		if code != 1 && code != 2 {
			flight.Blocked = true
			flight.Error = fmt.Errorf("native RF operation %d cannot construct a packet", code)
			m.publishRadioSubmissionLocked(radio, flight)
			continue
		}
		command := r
		on := code == 1
		command.Enabled = &on
		elements := radioElements(RadioSetting{Radio: radio, Enabled: &on})
		if on {
			elements = advancedRadioElements(command, ap, work.Capability, work.Rate)
		}
		ticket, err := m.engine.QueueAP(m.itemContext(context.WithoutCancel(ctx), "radio:"+strconv.Itoa(int(radio))), ap, 7, elements)
		if err != nil {
			flight.Blocked = true
			flight.Error = err
			m.publishRadioSubmissionLocked(radio, flight)
			continue
		}
		operation.accepted(code)
		flight.Pending = 1
		m.status[fmt.Sprintf("%s/radio:%d", ap.ID, radio)] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(radio)), State: "applying", At: time.Now()}
		tickets = append(tickets, ticket)
		flights = append(flights, flight)
		radios = append(radios, radio)
	}
	m.updateMasterRateStateLocked(event)
	m.mu.Unlock()
	for i, ticket := range tickets {
		flight := flights[i]
		radio := radios[i]
		ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishRadioSubmission(radio, flight, err) })
	}
}

// Rate settings are already embedded in the master's complete RF request.
// Do not manufacture another rate producer while waiting for that ACK.
func (m *Manager) updateMasterRateStateLocked(event *radioMasterEvent) {
	if event == nil || m.radioMasters[event.AP.ID] != event || !event.Ready || !event.RateTracked {
		return
	}
	if configurationKey(effectiveRatePolicy(m.config, event.AP), event.AP.ConnectedAt) != event.RateVersion {
		return
	}
	state := ApplyStatus{AP: event.AP.ID, Service: "rates", State: "verified", Reason: "速率参数由主控 RF 路径处理", At: time.Now()}
	for _, work := range event.Work {
		if work.Superseded {
			return
		}
		if !work.Consumed {
			return
		}
		if flight := work.Flight; flight != nil {
			if flight.Pending > 0 {
				state.State = "applying"
				continue
			}
			result := radioSubmissionStatus(0, flight)
			if result.State != "acknowledged" && result.State != "not_applicable" {
				state.State, state.Error = result.State, result.Error
				break
			}
			if state.State != "applying" && result.State == "acknowledged" {
				state.State = "acknowledged"
			}
		}
	}
	m.applied[event.AP.ID+"/rates"] = event.RateVersion
	m.status[event.AP.ID+"/rates"] = state
}

// A failed RF receipt cannot turn into an independent 30-second rate retry.
// Actual rate DB edits change this version and retain their own producer.
func (m *Manager) masterRateCurrentLocked(ap cweng.APStatus, version string) bool {
	event := m.radioMasters[ap.ID]
	if event == nil || !event.Ready || !event.RateTracked || event.RateVersion != version || !event.AP.ConnectedAt.Equal(ap.ConnectedAt) {
		return false
	}
	for _, work := range event.Work {
		if !work.Consumed || work.Superseded {
			return false
		}
	}
	return true
}
