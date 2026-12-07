package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type RadioSetting struct {
	AP         string         `json:"ap_id"`
	Radio      uint8          `json:"radio_id"`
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
		p.E = uint16(min(120, s.StatisticsInterval))
	}
	return p
}

func (m *Manager) statisticsControl() capwap.PrivStatisticsControl {
	m.mu.Lock()
	defer m.mu.Unlock()
	return reportingControl(m.config, "")
}

func (m *Manager) applyReporting(ctx context.Context, ap cweng.APStatus, cfg Config) {
	// V4/V6 _stats_ctl_pkt_send_cb selects general capability24.
	if !ap.HasCapability(24) {
		return
	}
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	key := ap.ID + "/reporting"
	value := reportingControl(cfg, ap.ID).AssembleValue()
	version := configurationKey(value, ap.ConnectedAt)
	m.mu.Lock()
	previous := m.status[key]
	done := m.applied[key] == version && ((previous.State != "failed" && previous.State != "failed_recovered") || time.Since(previous.At) < 30*time.Second)
	m.mu.Unlock()
	if done {
		return
	}
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	// V6 baseline frame 84: statistics enable and three 120-second periods.
	_, err := m.requestMasterPolicy(c, ap, []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x55, []capwap.PrivElementValue{{Type: 0x55, Value: value}})}})
	state := ApplyStatus{AP: ap.ID, Service: "reporting", State: "acknowledged", At: time.Now()}
	if err != nil {
		state.State = "failed"
		state.Error = err.Error()
	}
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	m.applied[key] = version
	m.status[key] = state

	m.mu.Unlock()
}
func (m *Manager) reconcileRadio(ctx context.Context, ap cweng.APStatus, r RadioSetting, revision uint64) {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	ctx = m.itemContext(ctx, fmt.Sprintf("radio:%d", r.Radio))
	key := ap.ID + "/radio:" + strconv.Itoa(int(r.Radio))
	version := configurationKey(r, ap.ConnectedAt)
	m.mu.Lock()
	previous := m.status[key]
	done := m.applied[key] == version && ((previous.State != "failed" && previous.State != "failed_recovered") || time.Since(previous.At) < 30*time.Second)
	m.mu.Unlock()
	if done {
		return
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var cap cweng.RadioCapability
	for _, v := range ap.Capabilities {
		if v.RadioID == r.Radio {
			cap = v
		}
	}
	recovered := false
	err := validateAdvanced(r, ap, cap)
	if err == nil {
		if !m.dirtyConfiguration(ap, generation) {
			return
		}
		if r.Enabled != nil && !*r.Enabled {
			// rdmngr_packet_create@614988 emits only admin-state2 when off.
			err = m.requestLocationDisable(c, ap, 7, radioElements(RadioSetting{Radio: r.Radio, Enabled: r.Enabled}), r.Radio, 0)
		} else if r.Advanced != nil {
			// 62978c: enqueue close, then the complete open configuration.
			// Both precede the batch checksum; no intermediate commit/sleep
			// and no native TDCP write may apply the transient OFF cache.
			off, on := false, true
			_, err = m.queueMasterCommand(c, ap, 7, radioElements(RadioSetting{Radio: r.Radio, Enabled: &off}))
			if err == nil {
				m.observeLocationDisabled(ap, r.Radio, 0, time.Now())
				command := r
				command.Enabled = &on
				var ticket *cweng.CommandTicket
				ticket, err = m.queueMasterCommand(c, ap, 7, advancedRadioElements(command, ap, cap))
				if err == nil {
					_, err = ticket.Wait(c)
				}
				if err != nil {
					// Retain the existing recovery guarantee after a rejected
					// complete ON request, but commit only after WLAN rebuild.
					_, recoveryErr := m.requestMasterPolicy(c, ap, radioElements(RadioSetting{Radio: r.Radio, Enabled: &on}))
					recovered = recoveryErr == nil
					if recoveryErr != nil {
						err = fmt.Errorf("%w; radio recovery failed: %v", err, recoveryErr)
					}
				}
			}
		} else {
			_, err = m.requestMasterPolicy(c, ap, advancedRadioElements(r, ap, cap))
		}
	}
	state := ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(r.Radio)), State: "acknowledged", At: time.Now()}
	if err != nil {
		state.State = "failed"
		if recovered {
			state.State = "failed_recovered"
		}
		state.Error = err.Error()
	}
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	m.applied[key] = version
	m.status[key] = state
	if err == nil || recovered {
		delete(m.applied, ap.ID+"/rates")
		for _, s := range m.config.Services {
			delete(m.applied, ap.ID+"/"+s.ID)
		}
	}
	m.mu.Unlock()

}

// Keep the radio configuration in one request, with one private TLV per
// vendor envelope. CWParseVendorPayload rejects extra TLVs in an envelope.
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
	manualChannel := r.Channel != nil
	manualAdvanced := r.Advanced != nil
	requestedAdvanced := r.Advanced
	manualLinkage := manualChannel || r.Advanced != nil || r.Enabled != nil || r.Bandwidth != nil
	var capability *cweng.RadioCapability
	var selectedAP cweng.APStatus
	for _, ap := range m.APs() {
		if ap.ID == r.AP {
			selectedAP = ap
			for _, c := range ap.Capabilities {
				if c.RadioID == r.Radio {
					copy := c
					capability = &copy
				}
			}
		}
	}
	if capability == nil {
		jsonReply(w, 400, map[string]string{"error": "该 AP 尚未上报对应射频能力"})
		return
	}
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
	if r.Channel == nil && r.Power == nil && r.Enabled == nil && r.Advanced == nil && r.Bandwidth == nil {
		jsonReply(w, 400, map[string]string{"error": "没有需要修改的设置"})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.config
	next.Version++
	next.Radios = append([]RadioSetting{}, m.config.Radios...)
	idx := -1
	for i, x := range next.Radios {
		if x.AP == r.AP && x.Radio == r.Radio {
			idx = i
			old := x
			if r.Enabled == nil {
				r.Enabled = old.Enabled
			}
			if r.Channel == nil {
				r.Channel = old.Channel
			}
			if r.Power == nil {
				r.Power = old.Power
				r.PowerLevel = old.PowerLevel
			}
			if r.Advanced == nil {
				r.Advanced = old.Advanced
				if r.Bandwidth == nil {
					r.Bandwidth = old.Bandwidth
				}
			}
			break
		}
	}
	if err := validateAdvanced(r, selectedAP, *capability); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if manualLinkage {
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

	if err := m.validateConfigForAPs(next); err != nil {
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
	_, err = ticket.Wait(ctx)
	return err
}
