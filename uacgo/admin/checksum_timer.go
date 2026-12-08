package admin

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"
	"uacgo/cweng"
)

type configurationCommitSnapshot struct {
	Config     Config
	Connection time.Time
	Revision   uint64
}

// One physical marker attempt can serve later runtime-only metadata. Its
// immutable receipt distinguishes ACK/rejection/no-recipient from settlement.
type checksumReceipt struct {
	Outcome, Error string
	Connection     time.Time
	Ticket         *cweng.CommandTicket
	observed       bool
}

type checksumCommit struct {
	Acknowledged bool
	Receipt      *checksumReceipt

	AP                   cweng.APStatus
	Config               Config
	Sum                  [16]byte
	Version              string
	Generation, Revision uint64
}

// The timer belongs to the AP DB entry, not a CAP session or config epoch.
// Pending.Sum is the copied timer payload; only the settlement metadata can
// follow newer runtime-only metadata with the very same physical attempt.
type configurationChecksumTimer struct {
	EntryID    uint32
	First      uint32
	Due        time.Time
	Pending    *checksumCommit
	Last       *checksumCommit
	Suppressed *checksumCommit // A consumed WLAN flag, independent of an older timer expiry.
}

type checksumDelivery struct {
	commit            *checksumCommit
	ticket            *cweng.CommandTicket
	err               error
	preparationFailed bool
	skipped           bool
}

func (m *Manager) wakeChecksumTimerLocked() {
	select {
	case m.checksumWake <- struct{}{}:
	default:
	}
}

func (m *Manager) rrmChecksumSuppressedLocked(ap cweng.APStatus) bool {
	state := m.wlanPackets[ap.ID]
	return state != nil && state.Connection.Equal(ap.ConnectedAt) && state.RRM
}

// RF/settings producers retain their direct RRM submission. The WLAN
// worker's pending flag is distinct and is consumed at drain even under RRM.
func (m *Manager) requestChecksumTimerLocked(ap cweng.APStatus) {
	if !ap.SupportsConfigurationChecksum() {
		return
	}
	if m.rrmChecksumSuppressedLocked(ap) {
		if m.checksumDirect == nil {
			m.checksumDirect = map[string]time.Time{}
		}
		m.checksumDirect[ap.ID] = ap.ConnectedAt
		return
	}
	m.requestWLANChecksumTimerLocked(ap)
}

func (m *Manager) requestWLANChecksumTimerLocked(ap cweng.APStatus) {
	if !ap.SupportsConfigurationChecksum() {
		return
	}
	if m.checksumRequests == nil {
		m.checksumRequests = map[string]time.Time{}
	}
	m.checksumRequests[ap.ID] = ap.ConnectedAt
}

func (m *Manager) hasChecksumRequestLocked(ap cweng.APStatus) bool {
	return !ap.ConnectedAt.IsZero() && (m.checksumRequests[ap.ID].Equal(ap.ConnectedAt) || m.checksumDirect[ap.ID].Equal(ap.ConnectedAt))
}

func sameChecksumCommit(p *checksumCommit, ap cweng.APStatus, version string, generation, revision uint64) bool {
	return p != nil && p.AP.ConnectedAt.Equal(ap.ConnectedAt) && p.Version == version && p.Generation == generation && p.Revision == revision
}

func sameSuppressedChecksumCommit(p *checksumCommit, ap cweng.APStatus, generation, revision uint64) bool {
	return p != nil && p.AP.ConnectedAt.Equal(ap.ConnectedAt) && p.Generation == generation && p.Revision == revision
}

func (m *Manager) checksumCommitQueuedLocked(ap cweng.APStatus, version string, generation, revision uint64) bool {
	if m.hasChecksumRequestLocked(ap) {
		return false
	}
	timer := m.checksumTimers[ap.ID]
	return timer != nil && (sameChecksumCommit(timer.Pending, ap, version, generation, revision) || sameChecksumCommit(timer.Last, ap, version, generation, revision) || sameSuppressedChecksumCommit(timer.Suppressed, ap, generation, revision))
}

// Native seconds are uint32 and the maximum test is strictly greater than60.
// Repeated requests retain First, and always use10+3, not a cumulative gap.
func checksumTimerDeadline(first, seconds uint32, now time.Time) (uint32, time.Time, bool) {
	if first != 0 && seconds-first > 60 {
		return 0, now, true
	}
	delay := 10 * time.Second
	if first == 0 {
		first = seconds
	} else {
		delay += 3 * time.Second
	}
	return first, now.Add(delay), false
}

// inventoryMu and mu held. Update the desired DB sum before arming. Sending
// an older timer snapshot later must not roll this value back in the Engine.
func (m *Manager) checksumMarkerLocked(ap cweng.APStatus, cfg, raw Config, revision uint64) ([16]byte, bool, error) {
	sum, projectionErr := m.nativeChecksumValueLocked(ap, raw)
	if projectionErr == nil {
		m.event("configuration.checksum_source", "ap_id", ap.ID, "format", "native-v4")
	} else {
		b, err := json.Marshal(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision})
		if err != nil {
			return sum, false, err
		}
		sum = md5.Sum(b)
		m.event("configuration.checksum_source", "ap_id", ap.ID, "format", "legacy-json", "unresolved_source", projectionErr.Error())
	}
	return sum, projectionErr == nil, m.engine.SetDesiredConfigChecksum(ap.ID, sum)
}

// Returns nil when a timer owns delivery. forceTimer is the synchronous
// multicast-change producer, which arms after submission, before its ACK.
func (m *Manager) submitChecksumCommit(ctx context.Context, ap cweng.APStatus, cfg, raw Config, generation, revision uint64, version string, forceTimer bool, now time.Time) (*checksumDelivery, bool) {
	m.inventoryMu.Lock()
	defer m.inventoryMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.submitChecksumCommitLocked(ctx, ap, cfg, raw, generation, revision, version, forceTimer, now)
}

// inventoryMu and mu held by the caller (including the WLAN empty callback).
func (m *Manager) submitChecksumCommitLocked(ctx context.Context, ap cweng.APStatus, cfg, raw Config, generation, revision uint64, version string, forceTimer bool, now time.Time) (*checksumDelivery, bool) {
	if !m.masterPolicyCurrentLocked(ap, generation) || m.batchRevision[ap.ID] != revision || raw.dispatchSnapshot && raw.dispatchGeneration != m.configurationGeneration {
		return nil, false
	}
	// A valid policy snapshot may predate a provenance-only DB refresh. Keep
	// its evaluated schedules, but read retained native bytes from today's DB.
	if raw.dispatchSnapshot {
		// Live region callbacks do not revoke this producer's generation.
		// A new checksum write reads their current AP/RF DB, whereas an
		// already armed timer or captured DELETE source keeps its old sum.
		raw.APRegionDB = m.config.APRegionDB
		raw.RegionRadios = m.config.RegionRadios
		raw.Radios = m.config.Radios
		raw.Services = append([]Service(nil), raw.Services...)
		for i := range raw.Services {
			for _, current := range m.config.Services {
				if current.ID == raw.Services[i].ID {
					raw.Services[i].NativeWLAN = current.NativeWLAN
					break
				}
			}
		}
	}
	if forceTimer {
		// The independent IGMP producer recalculates the current DB after its send.
		delete(m.checksumSources, ap.ID)
	} else if source := m.checksumSources[ap.ID]; source != nil && source.Pending {
		source.Pending = false
		m.requestWLANChecksumTimerLocked(ap)
	}
	sum, native, err := m.checksumMarkerLocked(ap, cfg, raw, revision)
	p := &checksumCommit{AP: ap, Config: cfg, Sum: sum, Version: version, Generation: generation, Revision: revision, Receipt: &checksumReceipt{Connection: ap.ConnectedAt}}
	if err != nil {
		return &checksumDelivery{commit: p, err: err, preparationFailed: true}, true
	}
	seconds := uint32(now.Unix())
	if now.IsZero() {
		now, seconds = checksumTimerNow() // Read the native clock after checksum update.
	}
	if m.checksumTimers == nil {
		m.checksumTimers = map[string]*configurationChecksumTimer{}
	}
	timer := m.checksumTimers[ap.ID]
	if timer == nil || timer.EntryID != ap.EntryID {
		timer = &configurationChecksumTimer{EntryID: ap.EntryID}
		m.checksumTimers[ap.ID] = timer
	}
	direct := !forceTimer && !ap.ConnectedAt.IsZero() && m.checksumDirect[ap.ID].Equal(ap.ConnectedAt)
	if direct {
		delete(m.checksumDirect, ap.ID)
		delete(m.checksumRequests, ap.ID) // RF sends now; the same drain consumes WLAN's flag.
		timer.Last, timer.Suppressed = p, nil
		return m.dispatchChecksumLocked(ctx, p), true
	}
	requested := forceTimer || m.checksumRequests[ap.ID].Equal(ap.ConnectedAt) && !ap.ConnectedAt.IsZero()
	if requested {
		if !forceTimer {
			delete(m.checksumRequests, ap.ID)
		}
		if !forceTimer && m.rrmChecksumSuppressedLocked(ap) {
			// The native empty WLAN worker clears md5_type even when RRM suppresses
			// rearming. Keep any older timer untouched; polling cannot revive this flag.
			timer.Suppressed = p
			return nil, true
		}
		var immediate bool
		timer.First, timer.Due, immediate = checksumTimerDeadline(timer.First, seconds, now)
		timer.Pending, timer.Last, timer.Suppressed = p, nil, nil
		m.status[ap.ID+"/configuration-commit"] = ApplyStatus{AP: ap.ID, Service: "configuration-commit", State: "queued", At: now}
		m.wakeChecksumTimerLocked()
		if !immediate {
			return nil, true
		}
		// The native maximum branch sends now, then stops/clears the timer
		// even if sender submission fails.
		timer.Pending, timer.Last, timer.Due = nil, p, time.Time{}
		return m.dispatchChecksumLocked(ctx, p), true
	}
	if timer.Pending != nil {
		if timer.Pending.Sum == sum {
			timer.Pending = p // Preserve payload/deadline, advance settlement only.
		}
		return nil, true
	}
	if sameChecksumCommit(timer.Last, ap, version, generation, revision) || sameSuppressedChecksumCommit(timer.Suppressed, ap, generation, revision) {
		return nil, true
	}
	// Runtime bookkeeping is not a new DB producer. Bind its latest
	// metadata to the already queued/completed attempt, including rejection
	// or no-recipient, without inventing another native send.
	if previous := timer.Last; previous != nil && previous.Receipt != nil && previous.Sum == sum && previous.AP.EntryID == ap.EntryID && previous.Receipt.Connection.Equal(ap.ConnectedAt) {
		p.Receipt = previous.Receipt
		if p.Receipt.Outcome == "waiting_report" && m.checksumReportMatchesLocked(ap, sum) {
			p.Receipt = &checksumReceipt{Outcome: "verified", Connection: ap.ConnectedAt}
		}
		p.Acknowledged = p.Receipt.Outcome == "acknowledged"
		timer.Last = p
		return &checksumDelivery{commit: p, ticket: p.Receipt.Ticket}, true
	}
	timer.Last = p
	if native {
		// checksum_update(...,0) writes the DB only. Batch observation is
		// not a native producer and must not synthesize a private41 send.
		p.Receipt.Outcome = "waiting_report"
		if m.checksumReportMatchesLocked(ap, sum) {
			p.Receipt.Outcome = "verified"
		}
		return &checksumDelivery{commit: p}, true
	}
	// Incomplete imported DB bytes still use the explicit legacy transition.
	return m.dispatchChecksumLocked(ctx, p), true
}

// mu held. A report proves digest equality, never a physical marker ACK.
func (m *Manager) checksumReportMatchesLocked(ap cweng.APStatus, sum [16]byte) bool {
	if current, ok := m.known[ap.ID]; ok {
		if current.EntryID != ap.EntryID || !current.ConnectedAt.Equal(ap.ConnectedAt) || !current.ConfigurationActive() {
			return false
		}
		ap = current
	}
	b, err := hex.DecodeString(ap.MultiLinkChecksum)
	return err == nil && len(b) == len(sum) && [16]byte(b) == sum
}

// Promote a waiting observation even when version/revision did not change.
// Physical failed/rejected receipts remain owned by their original send.
func (m *Manager) checksumReportDeliveryLocked(ap cweng.APStatus, version string, generation, revision uint64) *checksumDelivery {
	timer := m.checksumTimers[ap.ID]
	if timer == nil || timer.Pending != nil || m.hasChecksumRequestLocked(ap) || !sameChecksumCommit(timer.Last, ap, version, generation, revision) {
		return nil
	}
	p := timer.Last
	if p.Receipt == nil || p.Receipt.Outcome != "waiting_report" || !m.checksumReportMatchesLocked(ap, p.Sum) {
		return nil
	}
	next := *p
	next.Receipt = &checksumReceipt{Outcome: "verified", Connection: ap.ConnectedAt}
	timer.Last = &next
	return &checksumDelivery{commit: &next}
}

// mu held. Resolve the current master at expiry, as the native sender does.
// The origin epoch remains attached only to acknowledgement/slot settlement.
func (m *Manager) dispatchChecksumLocked(ctx context.Context, p *checksumCommit) *checksumDelivery {
	delivery := &checksumDelivery{commit: p}
	ap, known := m.known[p.AP.ID]
	if !known {
		ap = p.AP
	}
	if p.Receipt != nil {
		p.Receipt.Connection = ap.ConnectedAt
	}
	if ap.EntryID != p.AP.EntryID || !ap.ConfigurationActive() || !ap.SupportsConfigurationChecksum() {
		delivery.skipped = true
		return delivery
	}
	delivery.ticket, delivery.err = m.engine.QueueChecksumSnapshot(m.itemContext(ctx, "configuration-commit"), ap, p.Sum)
	if p.Receipt != nil {
		p.Receipt.Ticket = delivery.ticket
	}
	return delivery
}

func (m *Manager) finishChecksumDelivery(ctx context.Context, delivery *checksumDelivery) {
	m.observeChecksumDelivery(delivery)
	if delivery.ticket != nil {
		// Waiting is only an observation window. The accepted sender's actual
		// completion callback owns acknowledgement and durable settlement.
		wait, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, _ = delivery.ticket.Wait(wait)
		cancel()
	}
}

// Session-owned completions do not inherit an observer's waiting deadline.
func (m *Manager) observeChecksumDelivery(delivery *checksumDelivery) {
	if delivery == nil {
		return
	}
	if receipt := delivery.commit.Receipt; receipt != nil {
		m.mu.Lock()
		complete := receipt.Outcome != ""
		register := !receipt.observed
		receipt.observed = true
		m.mu.Unlock()
		if complete || delivery.ticket == nil {
			m.finishChecksumResult(delivery, delivery.err)
			return
		}
		if !register {
			return
		}
	}
	if delivery.ticket == nil {
		m.finishChecksumResult(delivery, delivery.err)
		return
	}
	delivery.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishChecksumResult(delivery, err) })
}

func (m *Manager) finishChecksumResult(delivery *checksumDelivery, err error) {
	p := delivery.commit
	m.mu.Lock()
	defer m.mu.Unlock()
	receipt := p.Receipt
	if receipt == nil {
		receipt = &checksumReceipt{}
	}
	if receipt.Outcome == "" {
		receipt.Outcome = "acknowledged"
		if delivery.skipped {
			receipt.Outcome = "not_applicable"
		}
		if err != nil {
			receipt.Outcome, receipt.Error = "failed", err.Error()
			if cweng.IsCommandRejection(err) {
				receipt.Outcome = "rejected"
			}
		}
	}
	p.Acknowledged = receipt.Outcome == "acknowledged"
	if p.Receipt != nil && !delivery.preparationFailed {
		// A newer native producer can own a timer with identical metadata/bytes.
		// Receipt identity, not digest equality, decides which completion owns it.
		timer := m.checksumTimers[p.AP.ID]
		if timer == nil || timer.Last == nil || timer.Last.Receipt != receipt || timer.Pending != nil {
			return
		}
		p = timer.Last
		p.Acknowledged = receipt.Outcome == "acknowledged"
	}
	if !m.masterPolicyCurrentLocked(p.AP, p.Generation) || m.batchRevision[p.AP.ID] != p.Revision || p.Config.dispatchSnapshot && p.Config.dispatchGeneration != m.configurationGeneration {
		return
	}
	state := ApplyStatus{AP: p.AP.ID, Service: "configuration-commit", State: receipt.Outcome, Error: receipt.Error, At: time.Now()}
	if delivery.skipped || receipt.Outcome == "not_applicable" {
		state.Reason = "发送时没有可接收配置摘要的主控会话"
	}
	m.applied[p.AP.ID+"/configuration-commit"], m.status[p.AP.ID+"/configuration-commit"] = p.Version, state
	if p.Acknowledged || receipt.Outcome == "verified" {
		m.settling[p.AP.ID] = commitSettlement{Version: p.Version, Connection: p.AP.ConnectedAt, Generation: p.Generation, Revision: p.Revision, State: receipt.Outcome}
		if err := m.completeAcknowledgedCommitLocked(p.AP, p.Config, p.Version, p.Generation, p.Revision); err != nil {
			state.State, state.Error = "failed", err.Error()
			m.status[p.AP.ID+"/configuration-commit"] = state
		}
	}
}

func (m *Manager) fireChecksumTimers(ctx context.Context, now time.Time) []*checksumDelivery {
	m.mu.Lock()
	defer m.mu.Unlock()
	var deliveries []*checksumDelivery
	for _, timer := range m.checksumTimers {
		if timer.Pending == nil || now.Before(timer.Due) {
			continue
		}
		p := timer.Pending
		timer.Pending, timer.Last, timer.First, timer.Due = nil, p, 0, time.Time{}
		deliveries = append(deliveries, m.dispatchChecksumLocked(ctx, p))
	}
	return deliveries
}

func (m *Manager) runChecksumTimers(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var waits sync.WaitGroup
	defer waits.Wait()
	for {
		m.mu.Lock()
		var due time.Time
		for _, entry := range m.checksumTimers {
			if entry.Pending != nil && (due.IsZero() || entry.Due.Before(due)) {
				due = entry.Due
			}
		}
		m.mu.Unlock()
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		var expiry <-chan time.Time
		if !due.IsZero() {
			timer.Reset(max(0, time.Until(due)))
			expiry = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-m.checksumWake:
		case now := <-expiry:
			for _, delivery := range m.fireChecksumTimers(ctx, now) {
				waits.Add(1)
				go func() { defer waits.Done(); m.finishChecksumDelivery(ctx, delivery) }()
			}
		}
	}
}

// Native WLAN worker empty branch arms independently of later reporting,
// roaming and policy callbacks. Unknown native DB bytes retain the explicit
// legacy transition at the normal batch commit instead of inventing a digest.
// inventoryMu and mu held.
func (m *Manager) wlanChecksumDrainLocked(ap cweng.APStatus) *checksumDelivery {
	if !ap.SupportsConfigurationChecksum() || !m.checksumRequests[ap.ID].Equal(ap.ConnectedAt) || ap.ConnectedAt.IsZero() {
		return nil
	}
	generation := m.masterPolicyGenerations[ap.ID]
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return nil
	}
	if source := m.checksumSources[ap.ID]; source != nil && source.Pending {
		if err := m.activateWLANDeleteChecksumLocked(ap, generation); err != nil {
			return &checksumDelivery{commit: &checksumCommit{AP: ap, Generation: generation, Revision: m.batchRevision[ap.ID]}, err: err, preparationFailed: true}
		}
	}
	if _, err := m.nativeChecksumValueLocked(ap, m.config); err != nil {
		m.event("configuration.checksum_drain_deferred", "ap_id", ap.ID, "unresolved_source", err.Error())
		return nil
	}
	cfg := effectiveRadioConfig(m.config, ap)
	cfg.Services = append([]Service(nil), cfg.Services...)
	for i := range cfg.Services {
		cfg.Services[i].Enabled = cfg.Services[i].Enabled && serviceOptions(cfg.Services[i]).Schedule.active(time.Now())
	}
	cfg.Services = wlanPolicyServices(cfg.Services)
	revision := m.batchRevision[ap.ID]
	version := configurationKey(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, _ := m.submitChecksumCommitLocked(context.Background(), ap, cfg, m.config, generation, revision, version, false, time.Time{})
	return delivery
}
