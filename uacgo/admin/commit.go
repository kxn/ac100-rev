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
	done := m.applied[key] == version && (previous.State != "failed" || time.Since(previous.At) < 30*time.Second)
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
		if !m.masterPolicyCurrentLocked(ap, generation) {
			m.mu.Unlock()
			return
		}
		settlement, exists := m.settling[ap.ID]
		refresh := exists && settlement.Version == version && !time.Now().Before(settlement.Ready)
		if err := m.settleWLANsLocked(ap.ID, version, ap.ConnectedAt, time.Now()); err != nil {
			m.status[key] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "failed", Error: err.Error(), At: time.Now()}
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		if refresh {
			m.mu.Lock()
			if !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision {
				m.mu.Unlock()
				return
			}
			// A deferred WLAN create becomes real only after settlement.
			// Re-notify its local slot then; an earlier c0 may have found
			// no VAP in the AP's steering module.
			if supportsChannelBySSID(ap) {
				delete(m.applied, ap.ID+"/working-channels-by-ssid")
			}
			m.settled[ap.ID] = configurationKey(cfg, ap.ConnectedAt)
			if m.settledVersions == nil {
				m.settledVersions = map[string]uint64{}
			}
			m.settledVersions[ap.ID] = cfg.Version
			m.status[key] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "acknowledged", At: time.Now()}
			m.event("configuration.settled", "ap_id", ap.ID, "session", ap.ConnectedAt, "config_version", cfg.Version, "meaning", "acknowledged_batch_and_local_reservation_hold_elapsed; requesting fresh telemetry")
			m.mu.Unlock()
			if ap.SupportsTDCP() {
				_ = m.reportAction(ctx, ap.ID, "off", "stop_report")
				_ = m.requestTelemetry(ctx, ap.ID)
			}
		}
		return
	}
	var err error
	checksum := ap.SupportsConfigurationChecksum()
	if checksum {
		err = m.checkpoint(m.itemContext(ctx, "configuration-commit"), ap.ID, snapshot, ap)
	}
	state := ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "acknowledged", At: time.Now()}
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
	if err == nil {
		ready := time.Now()
		if checksum {
			// This local reservation hold is not the native AP timer. XAP3007
			// private41 schedules ~330ms before applying the cache; physical
			// slot deletion/driver completion still needs separate evidence.
			ready = ready.Add(12 * time.Second)
		}
		m.settling[ap.ID] = commitSettlement{version, ap.ConnectedAt, ready}
		if !checksum {
			if err := m.settleWLANsLocked(ap.ID, version, ap.ConnectedAt, ready); err != nil {
				state.State, state.Error = "failed", err.Error()
				m.status[key] = state
			} else {
				m.settled[ap.ID] = configurationKey(cfg, ap.ConnectedAt)
				if m.settledVersions == nil {
					m.settledVersions = map[string]uint64{}
				}
				m.settledVersions[ap.ID] = cfg.Version
				m.event("configuration.settled", "ap_id", ap.ID, "session", ap.ConnectedAt, "config_version", cfg.Version, "meaning", "commands_acknowledged; AP_has_no_checksum_transport")
			}
		}
	}
	m.mu.Unlock()
}
