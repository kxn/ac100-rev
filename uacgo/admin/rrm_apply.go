package admin

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"time"
	"uacgo/cweng"
)

// This is live submission state, not persisted job completion or an AP ACK.
// The pointer also prevents an older dispatch from completing its replacement.
type rrmRFSubmission struct {
	Connection time.Time
	Generation uint64
	Signature  string
	Radios     map[uint8]string
}

type rrmRFReceipt struct {
	ticket  *cweng.CommandTicket
	radio   uint8
	version string
	outcome *rrmRFOutcome
}

type rrmRFOutcome struct {
	pending int
	err     error
	blocked bool
}

type rrmWLANObserver struct {
	flight *wlanPacketFlight
	ticket *cweng.CommandTicket
}

// rrm_set_to_all_ap submits the selected RFs without waiting for AP ACKs.
// is_rrm encloses the DB writes / RF submission, and callback6 follows the
// last selected RF. Keep this separate from the job's longer applying phase.
func (m *Manager) submitRRMRadioPlan(ctx context.Context, ap cweng.APStatus, cfg, raw Config) map[uint8]bool {
	m.inventoryMu.Lock()
	m.mu.Lock()
	ctx, generation, current := m.masterPolicyContextLocked(ctx, ap)
	if !current {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return nil
	}
	var job RRMJob
	var id string
	for key, j := range m.rrmJobs {
		if (j.State == "applying" || j.State == "failed" && j.submissionFailed) && j.Rule.usesV4() && (!j.CommonChannel || j.Phase != "") && j.Targets[ap.ID].Equal(ap.ConnectedAt) && (j.AppliedSignature == "" || j.AppliedSignature == wirelessConfigKey(raw)) {
			job, id = j, key
			break
		}
	}
	if id == "" {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return nil
	}
	if job.State == "failed" && job.submissions[ap.ID] != nil {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	selected := map[uint8]bool{}
	// The native loop still restores measured RFs whose channel/power pass
	// produced no change. Linked peers included by the DB setter also belong.
	for _, c := range ap.Capabilities {
		if c.FunctionType != 1 && !radioDisabled(cfg, ap.ID, c.RadioID) && (c.Band == "2.4 GHz" || c.Band == "5 GHz") && (job.Rule.Frequency != 1 || c.Band == "2.4 GHz") && (job.Rule.Frequency != 2 || c.Band == "5 GHz") {
			selected[c.RadioID] = true
		}
	}
	for _, change := range job.Changes {
		if change.AP == ap.ID && !radioDisabled(cfg, ap.ID, change.Radio) {
			selected[change.Radio] = true
		}
	}
	if len(selected) == 0 {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return selected
	}
	signature := wirelessConfigKey(raw)
	if old := job.submissions[ap.ID]; old != nil && old.Connection.Equal(ap.ConnectedAt) && old.Generation == generation && old.Signature == signature {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		return selected
	}
	if job.submissions == nil {
		job.submissions = map[string]*rrmRFSubmission{}
	}
	submission := &rrmRFSubmission{Connection: ap.ConnectedAt, Generation: generation, Signature: signature, Radios: map[uint8]string{}}
	job.submissions[ap.ID] = submission
	m.rrmJobs[id] = job
	progress := raw
	if job.before != nil {
		progress = *job.before
	}
	progress.Radios = append([]RadioSetting(nil), progress.Radios...)
	// Native group order is 2G, first5G, second5G, independently of RF IDs.
	caps := append([]cweng.RadioCapability(nil), ap.Capabilities...)
	sort.SliceStable(caps, func(i, j int) bool { return caps[i].RadioID < caps[j].RadioID })
	sort.SliceStable(caps, func(i, j int) bool { return caps[i].Band == "2.4 GHz" && caps[j].Band != "2.4 GHz" })
	state := m.wlanPacketStateLocked(ap)
	// Group1/2 do not write is_rrm on entry; retain an existing DB bit.
	for _, capability := range caps {
		if selected[capability.RadioID] && capability.Band == "2.4 GHz" {
			state.RRM = true
		}
	}
	var receipts []rrmRFReceipt
	var observers []rrmWLANObserver
	var failures []error
	var released []uint8
	observe := func(flight *wlanPacketFlight, ticket *cweng.CommandTicket) {
		if ticket != nil {
			observers = append(observers, rrmWLANObserver{flight, ticket})
		}
	}
	for _, capability := range caps {
		radio := capability.RadioID
		if !selected[radio] {
			continue
		}
		setting, _ := linkageRadioState(cfg, ap, radio)
		setting.Frequency = nil
		key := ap.ID + "/radio:" + strconv.Itoa(int(radio))
		version := configurationKey(setting, ap.ConnectedAt)
		submission.Radios[radio] = version
		m.supersedeRadioMasterLocked(ap, radio)
		delete(m.radioFlights, radioSlot{ap.ID, radio})
		m.applied[key] = version
		m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(radio)), State: "blocked", At: time.Now()}
		if err := validateAdvanced(setting, ap, capability); err != nil {
			m.noteRRMRFBlockedLocked(key, err)
			failures = append(failures, err)
			continue
		}
		// apmngr_checksum_update(...,0) writes the desired DB only. is_rrm
		// does not turn it into a packet; the end callback owns timer delivery.
		putLinkedRadio(&progress, setting)
		m.replaceActiveChecksumSourceLocked(ap.ID)
		m.dirtyAPLocked(ap.ID)
		if _, _, err := m.checksumMarkerLocked(ap, effectiveRadioConfig(progress, ap), progress, m.batchRevision[ap.ID]); err != nil {
			m.noteRRMRFBlockedLocked(key, err)
			failures = append(failures, err)
			continue
		}
		operation := m.radioOperationLocked(ap, radio, true)
		operation.Reinit, operation.Operation = true, 2
		operation.prepare(true)
		off, on := false, true
		offTicket, err := m.engine.QueueAP(ctx, ap, 7, radioElements(RadioSetting{Radio: radio, Enabled: &off}))
		if err != nil {
			m.noteRRMRFBlockedLocked(key, err)
			failures = append(failures, err)
			continue
		}
		operation.accepted(2)
		outcome := &rrmRFOutcome{pending: 1}
		receipts = append(receipts, rrmRFReceipt{offTicket, radio, version, outcome})
		// Station/PMK release is observed after unlocking, but before returning
		// to the outer controller. The RF DB / WLAN callbacks run before ACK.
		released = append(released, radio)
		observe(m.radioWLANCallbackLocked(ctx, ap, radio, false))
		setting.Enabled = &on
		operation.prepare(true)
		ticket, err := m.engine.QueueAP(ctx, ap, 7, advancedRadioElements(setting, ap, capability, effectiveRatePolicy(cfg, ap)))
		if err != nil {
			outcome.blocked = true
			outcome.err = err
			m.noteRRMRFBlockedLocked(key, err)
			failures = append(failures, err)
			continue
		}
		operation.accepted(1)
		outcome.pending++
		observe(m.radioWLANCallbackLocked(ctx, ap, radio, true))
		m.applied[key] = version
		m.status[key] = ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(radio)), State: "applying", At: time.Now()}
		receipts = append(receipts, rrmRFReceipt{ticket, radio, version, outcome})
	}
	// rrm_ap_is_rrm_set(...,1) clears before RD callback6. A native WLAN
	// drain can now arm its timer while the already queued RFs await ACK.
	state.RRM = false
	if len(selected) > 0 {
		observe(m.startWLANRadioChecksumLocked(ctx, ap))
	}
	if len(failures) > 0 {
		// Submission failures have no native ACK-driven rollback/recovery loop.
		m.event("rrm.rf_submission_failed", "ap_id", ap.ID, "job_id", id, "error", errors.Join(failures...).Error())
	}
	allSubmitted := true
	for target := range job.Targets {
		allSubmitted = allSubmitted && job.submissions[target] != nil
	}
	if allSubmitted {
		job.submissionFailed = false
		job.before = nil
		m.rrmJobs[id] = job
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	for _, radio := range released {
		m.observeLocationDisabled(ap, radio, 0, time.Now())
	}
	for _, receipt := range receipts {
		receipt := receipt
		receipt.ticket.OnComplete(func(_ cweng.CommandResult, err error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			live := m.rrmJobs[id]
			if live.submissions[ap.ID] != submission || !m.masterPolicyCurrentLocked(ap, generation) {
				return
			}
			key := ap.ID + "/radio:" + strconv.Itoa(int(receipt.radio))
			if m.applied[key] != receipt.version {
				return
			}
			receipt.outcome.err = errors.Join(receipt.outcome.err, err)
			receipt.outcome.pending--
			if receipt.outcome.pending > 0 {
				return
			}
			result := ApplyStatus{AP: ap.ID, Service: "radio:" + strconv.Itoa(int(receipt.radio)), State: "acknowledged", At: time.Now()}
			if combined := receipt.outcome.err; combined != nil {
				result.State = "failed"
				result.Error = combined.Error()
				if cweng.IsCommandRejection(combined) {
					result.State = "rejected"
				}
			}
			if receipt.outcome.blocked {
				result.State = "blocked"
			}
			m.status[key] = result
		})
	}
	for _, observer := range observers {
		observer := observer
		observer.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(ap, observer.flight, err) })
	}
	return selected
}

func (m *Manager) noteRRMRFBlockedLocked(key string, err error) {
	status := m.status[key]
	status.State, status.Error, status.At = "blocked", err.Error(), time.Now()
	m.status[key] = status
}
