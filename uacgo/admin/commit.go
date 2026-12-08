package admin

import (
	"context"
	"slices"
	"strconv"
	"time"
	"uacgo/cweng"
)

// Only AP capability4/51 selects the checksum transport. On the XAP3007
// family AC capability51 independently selects deferred cache application.
// Legacy APs finish on command ACKs without a private41 marker or cache delay.
func (m *Manager) commitAP(ctx context.Context, ap cweng.APStatus, cfg Config) {
	m.commitAPWithChecksumConfig(ctx, ap, cfg, cfg)
}

func (m *Manager) commitAPWithChecksumConfig(ctx context.Context, ap cweng.APStatus, cfg, checksumConfig Config) {
	cfg.Services = wlanPolicyServices(cfg.Services)
	ctx, generation, current := m.configurationBatchContext(ctx, ap, checksumConfig)
	if !current {
		return
	}
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	snapshot := configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}
	version := configurationKey(snapshot, ap.ConnectedAt)
	key := ap.ID + "/configuration-commit"
	m.mu.Lock()
	previous := m.status[key]
	settlement, awaitingDurability := m.settling[ap.ID]
	awaitingDurability = awaitingDurability && settlement.Version == version && settlement.Generation == generation && settlement.Revision == revision && settlement.Connection.Equal(ap.ConnectedAt)
	done := m.applied[key] == version && (awaitingDurability || previous.State != "failed" || time.Since(previous.At) < 30*time.Second)
	bandKey := ap.ID + "/band-navigation"
	// Accepted master runtime requests have independent receipts. The
	// native multi-link listener ignores the aggregate master return before
	// scheduling its checksum; their late diagnostics do not own this flag.
	failedDiagnostic := func(kind string) bool {
		key := ap.ID + "/" + kind
		return m.runtimeControls[key] == nil && m.status[key].State == "failed"
	}
	failed := cfg.BandNavigation != nil && ap.HasCapability(3) && m.applied[bandKey] == configurationKey(cfg.BandNavigation, ap.ConnectedAt) && failedDiagnostic("band-navigation")
	failed = failed || failedDiagnostic("ap-settings")
	failed = failed || m.status[ap.ID+"/rates"].State == "failed" || m.status[ap.ID+"/protection"].State == "failed" || m.status[ap.ID+"/storm"].State == "failed"
	failed = failed || failedDiagnostic("balance")
	// Runtime9d/57 receipts do not own the native RF/WLAN checksum flag.
	// A failed runtime result cannot prevent an independent DB producer's
	// flag from reaching its timer or keep its real receipt from settling.
	failed = failed || m.status[ap.ID+"/mesh-network"].State == "failed"
	failed = failed || m.status[ap.ID+"/wlan-deletions"].State == "failed"
	for _, s := range cfg.Services {
		st, exists := m.status[ap.ID+"/"+s.ID]
		if exists && st.State == "failed" && m.applied[ap.ID+"/"+s.ID] == serviceVersion(s, ap, cfg) {
			failed = true
		}
	}
	for _, p := range cfg.VLANPools {
		if supportsPool(ap) && m.status[ap.ID+"/vlan-pool:"+strconv.Itoa(int(p.ID))].State == "failed" {
			failed = true
		}
	}
	for _, r := range cfg.Radios {
		if ap.SupportsConfigurationChecksum() && r.AP == ap.ID && slices.ContainsFunc(ap.Capabilities, func(c cweng.RadioCapability) bool { return c.RadioID == r.Radio }) && m.status[ap.ID+"/radio:"+strconv.Itoa(int(r.Radio))].State == "failed" {
			failed = true
		}
	}
	m.mu.Unlock()
	if failed {
		return
	}
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision || checksumConfig.dispatchSnapshot && checksumConfig.dispatchGeneration != m.configurationGeneration {
		m.mu.Unlock()
		return
	}
	if !ap.SupportsConfigurationChecksum() {
		if state := m.legacyRadioCommitStateLocked(ap, cfg, generation); state != nil {
			m.status[key] = *state
			if state.State != "queued" {
				m.applied[key] = version
			}
			m.mu.Unlock()
			return
		}
	}
	reported := m.checksumReportDeliveryLocked(ap, version, generation, revision)
	queued := m.checksumCommitQueuedLocked(ap, version, generation, revision)
	m.mu.Unlock()
	if reported != nil {
		m.finishChecksumDelivery(ctx, reported)
		return
	}
	if queued && !done {
		return
	}
	if done {
		m.mu.Lock()
		if !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision || checksumConfig.dispatchSnapshot && checksumConfig.dispatchGeneration != m.configurationGeneration {
			m.mu.Unlock()
			return
		}
		if err := m.completeAcknowledgedCommitLocked(ap, cfg, version, generation, revision); err != nil {
			m.status[key] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "failed", Error: err.Error(), At: time.Now()}
		}
		m.mu.Unlock()
		return
	}
	if ap.SupportsConfigurationChecksum() {
		delivery, current := m.submitChecksumCommit(ctx, ap, cfg, checksumConfig, generation, revision, version, false, time.Time{})
		if current && delivery != nil {
			m.finishChecksumDelivery(ctx, delivery)
		}
		return
	}
	m.finishChecksumDelivery(ctx, &checksumDelivery{commit: &checksumCommit{AP: ap, Config: cfg, Version: version, Generation: generation, Revision: revision}})
}

// Completion records a controller batch ACK or matching AP checksum report,
// separately from physical driver application. AP private41/cache delivery
// is asynchronous and owns its timer.
func (m *Manager) completeAcknowledgedCommitLocked(ap cweng.APStatus, cfg Config, version string, generation, revision uint64) error {
	st, exists := m.settling[ap.ID]
	if !exists || st.Version != version || st.Generation != generation || st.Revision != revision || !st.Connection.Equal(ap.ConnectedAt) || !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision || cfg.dispatchSnapshot && cfg.dispatchGeneration != m.configurationGeneration {
		return nil
	}
	if err := m.settleWLANsLocked(ap.ID, version, ap.ConnectedAt); err != nil {
		return err
	}
	m.settled[ap.ID] = configurationKey(cfg, ap.ConnectedAt)
	if m.settledVersions == nil {
		m.settledVersions = map[string]uint64{}
	}
	m.settledVersions[ap.ID] = cfg.Version
	state, reason := st.State, ""
	meaning := "controller_batch_acknowledged; AP_cache_and_driver_application_are_asynchronous"
	if state == "" {
		state = "acknowledged"
	}
	if state == "verified" {
		reason = "AP 上报的配置摘要一致"
		meaning = "AP_reported_checksum_matches; driver_application_is_not_verified"
	}
	m.status[ap.ID+"/configuration-commit"] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: state, Reason: reason, At: time.Now()}
	m.event("configuration.settled", "ap_id", ap.ID, "session", ap.ConnectedAt, "config_version", cfg.Version, "meaning", meaning)
	return nil
}
