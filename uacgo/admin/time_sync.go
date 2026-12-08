package admin

import (
	"context"
	"fmt"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func (m *Manager) masterTimeSyncNeeded(ap cweng.APStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if current, ok := m.known[ap.ID]; ok && current.ConnectedAt.Equal(ap.ConnectedAt) {
		if !current.ConfigurationActive() {
			return
		}
		if m.masterReplayVersions == nil {
			m.masterReplayVersions = map[string]string{}
		}
		m.invalidateMasterPolicyLocked(ap.ID)
		if m.runtimeMasterResync == nil {
			m.runtimeMasterResync = map[string]time.Time{}
		}
		m.runtimeMasterResync[ap.ID] = ap.ConnectedAt
		if m.runtimeMasterSerial == nil {
			m.runtimeMasterSerial = map[string]uint64{}
		}
		m.runtimeMasterSerial[ap.ID]++
		m.wlanPacketStateLocked(ap).MulticastMaster = true
		delete(m.meshMasterSnapshots, ap.ID)
		// These original master callbacks ignore the checksum-changed argument.
		// RF/rates/WLAN signatures remain intact on a matching-checksum entry.
		for _, kind := range []string{"master-time-sync", "usb", "ap-settings", "band-navigation", "storm", "protection", "protection-arp", "protection-dhcp", "balance", "mesh-network", "multicast-groups", "multicast-parameters:112", "multicast-parameters:114", "multicast-parameters:201", "reporting", "roaming-mode", "roaming", "master-working-channels"} {
			key := ap.ID + "/" + kind
			if version := m.applied[key]; version != "" {
				m.masterReplayVersions[key] = version
			}
			delete(m.applied, key)
			delete(m.runtimeControls, key)
		}
		m.queueMeshMasterLocked(ap)
		next := m.config
		radioReady := true
		if prepareRadioAXState(&next, ap, true) {
			if err := m.saveAPEventConfig(next); err != nil {
				radioReady = false
				m.event("radio.defaults_retry_failed", "ap_id", ap.ID, "error", eventError(err))
			}
		}
		if radioReady {
			m.finalizeRadioMasterLocked(ap)
		}
		m.wakeConfiguration()
	}
}

type masterPolicyGenerationKey struct{}

func (m *Manager) invalidateMasterPolicyLocked(id string) {
	if m.masterPolicyGenerations == nil {
		m.masterPolicyGenerations = map[string]uint64{}
	}
	m.masterPolicyGenerations[id]++
}

// Static producers share the master epoch too. A late RF/WLAN ACK must not
// restore a signature cleared by a changed-checksum callback or reconnect.
func (m *Manager) dirtyConfiguration(ap cweng.APStatus, generation uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return false
	}
	m.replaceActiveChecksumSourceLocked(ap.ID)
	m.dirtyAPLocked(ap.ID)
	m.requestChecksumTimerLocked(ap)
	return true
}

// A non-deletion WLAN producer writes the current WLAN DB, replacing even a
// deletion checksum which has not reached its packet-worker callback yet.
func (m *Manager) dirtyWLANConfiguration(ap cweng.APStatus, generation uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return false
	}
	delete(m.checksumSources, ap.ID)
	m.dirtyAPLocked(ap.ID)
	m.requestWLANChecksumTimerLocked(ap)
	return true
}

// A matching-checksum master callback replays runtime controls without
// scheduling another checksum. Treating a replay as a config edit would
// make capability51 reports create an endless marker/report feedback loop.
func (m *Manager) dirtyMasterPolicy(ap cweng.APStatus, generation uint64, kind, version string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dirtyMasterPolicyLocked(ap, generation, kind, version)
}

func (m *Manager) dirtyMasterPolicyLocked(ap cweng.APStatus, generation uint64, kind, version string) bool {
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return false
	}
	if m.masterReplayVersions[ap.ID+"/"+kind] != version {
		m.batchRevision[ap.ID]++
		delete(m.applied, ap.ID+"/configuration-commit")
		delete(m.settling, ap.ID)
		delete(m.settled, ap.ID)
	}
	return true
}

func (m *Manager) masterPolicyCurrentLocked(ap cweng.APStatus, generation uint64) bool {
	if m.masterPolicyGenerations[ap.ID] != generation {
		return false
	}
	current, ok := m.known[ap.ID]
	return !ok || current.ConnectedAt.Equal(ap.ConnectedAt) && current.ConfigurationActive()
}

// Pin the whole reconciliation batch. An ACK from work started before another
// master event must not consume that event's unconditional runtime callbacks.
func (m *Manager) masterPolicyContext(ctx context.Context, ap cweng.APStatus) (context.Context, uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.masterPolicyContextLocked(ctx, ap)
}

// Snapshot acquisition precedes AP enumeration and worker launch. An old
// snapshot cannot acquire a newer master epoch after a configuration writer.
func (m *Manager) configurationBatchContext(ctx context.Context, ap cweng.APStatus, cfg Config) (context.Context, uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg.dispatchSnapshot && cfg.dispatchGeneration != m.configurationGeneration {
		m.wakeConfiguration()
		return ctx, m.masterPolicyGenerations[ap.ID], false
	}
	return m.masterPolicyContextLocked(ctx, ap)
}

func (m *Manager) masterPolicyContextLocked(ctx context.Context, ap cweng.APStatus) (context.Context, uint64, bool) {
	generation := m.masterPolicyGenerations[ap.ID]
	if pinned, ok := ctx.Value(masterPolicyGenerationKey{}).(uint64); ok && pinned != generation {
		return ctx, pinned, false
	}
	return context.WithValue(ctx, masterPolicyGenerationKey{}, generation), generation, m.masterPolicyCurrentLocked(ap, generation)
}

// Validate the callback generation through FIFO submission. QueueAP takes no
// session mutex, so this keeps Manager -> session lock inversion out of callbacks.
func (m *Manager) requestMasterPolicy(ctx context.Context, ap cweng.APStatus, elements []capwap.Element) (cweng.CommandResult, error) {
	return m.requestMasterCommand(ctx, ap, 7, elements)
}

func (m *Manager) requestMasterCommand(ctx context.Context, ap cweng.APStatus, kind uint32, elements []capwap.Element) (cweng.CommandResult, error) {
	ticket, err := m.queueMasterCommand(ctx, ap, kind, elements)
	if err != nil {
		return cweng.CommandResult{}, err
	}
	return ticket.Wait(ctx)
}

func (m *Manager) queueMasterCommand(ctx context.Context, ap cweng.APStatus, kind uint32, elements []capwap.Element) (*cweng.CommandTicket, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	generation, ok := ctx.Value(masterPolicyGenerationKey{}).(uint64)
	if !ok || !m.masterPolicyCurrentLocked(ap, generation) {
		return nil, fmt.Errorf("AP master callback superseded")
	}
	return m.engine.QueueAP(ctx, ap, kind, elements)
}

// ac_passthrough_init registers a priority130 master callback, after the
// RF/WLAN/report producers. Resync invalidates this key on later master
// events too; ordinary reconciliation ticks do not keep resetting AP clocks.
func (m *Manager) applyMasterTimeSync(ctx context.Context, ap cweng.APStatus) {
	if !ap.SupportsTDCP() {
		return
	}
	key := ap.ID + "/master-time-sync"
	version := configurationKey("master-time-sync", ap.ConnectedAt)
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return
	}
	done := m.applied[key] == version
	if done {
		return
	}
	if ticket, err := m.engine.QueueTimeSync(ctx, ap); err == nil && ticket != nil {
		m.applied[key] = version
	}
}
