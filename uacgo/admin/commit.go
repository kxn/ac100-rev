package admin

import (
	"context"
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
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	snapshot := struct {
		Config     Config
		Connection time.Time
		Revision   uint64
	}{cfg, ap.ConnectedAt, revision}
	version := configurationKey(snapshot, ap.ConnectedAt)
	key := ap.ID + "/configuration-commit"
	m.mu.Lock()
	previous := m.status[key]
	settlement, awaitingDurability := m.settling[ap.ID]
	awaitingDurability = awaitingDurability && settlement.Version == version && settlement.Generation == generation && settlement.Revision == revision && settlement.Connection.Equal(ap.ConnectedAt)
	done := m.applied[key] == version && (awaitingDurability || previous.State != "failed" || time.Since(previous.At) < 30*time.Second)
	bandKey := ap.ID + "/band-navigation"
	failed := cfg.BandNavigation != nil && ap.HasCapability(3) && m.applied[bandKey] == configurationKey(cfg.BandNavigation, ap.ConnectedAt) && m.status[bandKey].State == "failed"
	failed = failed || m.status[ap.ID+"/ap-settings"].State == "failed"
	failed = failed || m.status[ap.ID+"/rates"].State == "failed" || m.status[ap.ID+"/protection"].State == "failed" || m.status[ap.ID+"/storm"].State == "failed"
	failed = failed || m.status[ap.ID+"/balance"].State == "failed" || m.status[ap.ID+"/roaming"].State == "failed"
	failed = failed || m.status[ap.ID+"/roaming-mode"].State == "failed"
	failed = failed || m.status[ap.ID+"/mesh-network"].State == "failed"
	failed = failed || m.status[ap.ID+"/multicast-groups"].State == "failed"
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
		if r.AP == ap.ID && m.status[ap.ID+"/radio:"+strconv.Itoa(int(r.Radio))].State == "failed" {
			failed = true
		}
	}
	m.mu.Unlock()
	if failed {
		return
	}
	if done {
		m.mu.Lock()
		if !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision {
			m.mu.Unlock()
			return
		}
		if err := m.completeAcknowledgedCommitLocked(ap, cfg, version, generation, revision); err != nil {
			m.status[key] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "failed", Error: err.Error(), At: time.Now()}
		}
		m.mu.Unlock()
		return
	}
	var err error
	checksum := ap.SupportsConfigurationChecksum()
	if checksum {
		var marker any = snapshot
		sum, projectionErr := m.nativeConfigurationChecksum(ap, checksumConfig)
		if projectionErr == nil {
			marker = sum
			m.event("configuration.checksum_source", "ap_id", ap.ID, "format", "native-v4")
		} else {
			// Legacy Go stores and live PSK edits can lack original DB
			// bytes. Retain the old transport behavior explicitly until
			// those sources are reconstructed; never label it native MD5.
			m.event("configuration.checksum_source", "ap_id", ap.ID, "format", "legacy-json", "unresolved_source", projectionErr.Error())
		}
		err = m.checkpoint(m.itemContext(ctx, "configuration-commit"), ap.ID, marker, ap)
	}
	state := ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "acknowledged", At: time.Now()}
	if err != nil {
		state.State = "failed"
		state.Error = err.Error()
	}
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision {
		m.mu.Unlock()
		return
	}
	m.applied[key] = version
	m.status[key] = state
	if err == nil {
		m.settling[ap.ID] = commitSettlement{Version: version, Connection: ap.ConnectedAt, Generation: generation, Revision: revision}
		if err := m.completeAcknowledgedCommitLocked(ap, cfg, version, generation, revision); err != nil {
			state.State, state.Error = "failed", err.Error()
			m.status[key] = state
		}
	}
	m.mu.Unlock()
}

// Completion describes the acknowledged controller batch, not physical AP
// application. AP private41/cache delivery is asynchronous and owns its timer.
func (m *Manager) completeAcknowledgedCommitLocked(ap cweng.APStatus, cfg Config, version string, generation, revision uint64) error {
	st, exists := m.settling[ap.ID]
	if !exists || st.Version != version || st.Generation != generation || st.Revision != revision || !st.Connection.Equal(ap.ConnectedAt) || !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision {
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
	m.status[ap.ID+"/configuration-commit"] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "acknowledged", At: time.Now()}
	m.event("configuration.settled", "ap_id", ap.ID, "session", ap.ConnectedAt, "config_version", cfg.Version, "meaning", "controller_batch_acknowledged; AP_cache_and_driver_application_are_asynchronous")
	return nil
}
