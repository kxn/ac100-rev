package cweng

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"uacgo/capwap"
)

// Original AP DB checksum is controller-owned. It must never be learned
// from the AP's report. Keep it across both reconnect and daemon restart.
func (e *Engine) UseConfigChecksumStore(path string) error {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	sums := map[string][16]byte{}
	if err == nil {
		if err = json.Unmarshal(data, &sums); err != nil {
			return err
		}
	}
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	e.configChecksums = sums
	e.checksumPath = path
	return nil
}
func (e *Engine) configChecksum(id string) [16]byte {
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	return e.configChecksums[id]
}
func (e *Engine) noteConfigChecksum(id string, sum [16]byte) error {
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	if old, ok := e.configChecksums[id]; ok && old == sum {
		return nil
	}
	next := map[string][16]byte{}
	for id, v := range e.configChecksums {
		next[id] = v
	}
	next[id] = sum
	return e.writeConfigChecksumsLocked(next)
}

func (e *Engine) writeConfigChecksumsLocked(next map[string][16]byte) error {
	if e.checksumPath != "" {
		b, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(e.checksumPath), ".config-checksums-*")
		if err != nil {
			return err
		}
		name := f.Name()
		defer os.Remove(name)
		if _, err = f.Write(append(b, '\n')); err != nil {
			f.Close()
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
		if err = os.Rename(name, e.checksumPath); err != nil {
			return err
		}
	}
	e.configChecksums = next
	return nil
}

// Updating the controller DB and sending a saved timer payload are distinct
// native operations. An old timer must not overwrite a newer desired sum.
func (e *Engine) SetDesiredConfigChecksum(id string, sum [16]byte) error {
	return e.noteConfigChecksum(id, sum)
}

// An ordinary disconnect retains the DB entry. A real entry deletion must
// not let a later AP with the same MAC inherit its predecessor's checksum.
func (e *Engine) ForgetDesiredConfigChecksum(id string) error {
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	if _, exists := e.configChecksums[id]; !exists {
		return nil
	}
	next := make(map[string][16]byte, len(e.configChecksums)-1)
	for key, sum := range e.configChecksums {
		if key != id {
			next[key] = sum
		}
	}
	err := e.writeConfigChecksumsLocked(next)
	// AP removal has its own durable journal. Clear the live DB even if
	// fan-out failed; recovery retries the persisted deletion at startup.
	e.configChecksums = next
	return err
}

func (e *Engine) QueueChecksumSnapshot(ctx context.Context, ap APStatus, sum [16]byte) (*CommandTicket, error) {
	return e.QueueAP(ctx, ap, 7, []capwap.Element{vendorElement(0x41, sum[:])})
}

func (e *Engine) registerMultiLink() {
	e.Register(9, 100, "multi_link_request", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		s := ctx.Session
		if s.apEntry == nil {
			return true
		}
		var link *uint32
		var sum *[16]byte
		if b, ok := firstPrivateElement(req, 0x40); ok {
			if v, err := capwap.ParsePrivAPSwitchLink(b); err == nil {
				link = &v
			}
		}
		if b, ok := firstPrivateElement(req, 0x41); ok {
			if v, err := capwap.ParsePrivAPConfigChecksum(b); err == nil {
				sum = &v
			}
		}
		if link == nil && sum == nil {
			return true
		}
		id := sessionID(s)
		s.expectedChecksum = e.configChecksum(id)
		s.multiChanged = e.multiLinkChanged(id)
		if sum != nil {
			s.multiLinkChecksumChanged(*sum)
		}
		// 664354 unconditionally marks configuration changed again at its tail,
		// after constructing this response. This is not consumption of the flag.
		defer func() { s.multiChanged = true; e.setMultiLinkChanged(id, true) }()
		before, beforeSet := s.multiLink, s.multiLinkSet
		var code uint32
		var haveCode bool
		if s.apEntry.HasCapability(4) {
			code, haveCode = s.evalMultiLink(link, nil)
		} else if s.apEntry.HasCapability(51) {
			s.multiLink, s.multiLinkSet = 1, true
		}
		masterCallback := s.multiLink == 1 && (before != 1 || !beforeSet || !s.apEntry.HasCapability(4) && s.apEntry.HasCapability(51))
		if masterCallback {
			e.queueMasterAddresses(s.statusLocked())
		}
		if (link != nil || sum != nil) && e.OnMultiLink != nil {
			e.OnMultiLink(id, s.Created, link, sum)
		}
		if before != s.multiLink || beforeSet != s.multiLinkSet {
			e.observeSessionState(s.statusLocked())
		}
		// Configuration synchronization callbacks are invoked on master entry
		// (and on capability51 reports), not on a repeated old link value.
		if masterCallback {
			e.fireMasterCallback(s.statusLocked(), s.multiChanged)
		}
		if masterCallback && s.multiChanged && e.OnConfigurationResync != nil {
			e.OnConfigurationResync(s.statusLocked())
		}
		if e.MultiLinkResult != nil {
			if c, ok := e.MultiLinkResult(id, link, sum); ok {
				code, haveCode = c, true
			}
		}
		if haveCode {
			rsp.Elements = append(rsp.Elements, vendorElement(0x40, capwap.AppendUint32BE(nil, code)))
		} else if !s.apEntry.HasCapability(4) && s.apEntry.HasCapability(51) {
			changed := byte(0)
			if s.multiChanged {
				changed = 1
			}
			rsp.Elements = append(rsp.Elements, vendorElement(0x85, []byte{changed}))
		}
		return true
	})
}

func (a APStatus) ConfigurationActive() bool {
	if !a.Online {
		return false
	}
	if !a.HasCapability(4) && !a.HasCapability(51) && !(a.Encapsulated && a.ProductType == 1) {
		return true
	}
	return a.MultiLinkSet && a.MultiLink == 1
}

// _multi_link_enter_run_cb@663cf0 and _multi_link_child_status_set@663af4:
// role5 (encapsulated router) follows its CAP's master/standby state.
// All callers own this AP's session mutex; consult the separate DB view
// rather than acquiring a parent mutex under a child callback.
func (e *Engine) inheritEncapsulatedLink(ap APStatus) APStatus {
	if !ap.Encapsulated || ap.ProductType != 1 {
		return ap
	}
	e.meshMu.Lock()
	parent, ok := e.meshAPs[ap.MeshParent]
	e.meshMu.Unlock()
	ap.MultiLink, ap.MultiLinkSet = 0, true
	if ok && parent.AP.MultiLinkSet && parent.AP.MultiLink == 1 {
		ap.MultiLink = 1
	}
	if ap.liveSession != nil {
		ap.liveSession.multiLink, ap.liveSession.multiLinkSet = ap.MultiLink, true
	}
	return ap
}
func (e *Engine) refreshEncapsulatedLink(s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead || s.State != StateRun {
		return
	}
	previous, set := s.multiLink, s.multiLinkSet
	ap := e.inheritEncapsulatedLink(s.statusLocked())
	changed := previous != s.multiLink || !set
	if changed && s.multiLink == 1 {
		e.queueMasterAddresses(ap)
	}
	e.observeSessionState(ap)
	if changed {
		s.multiChanged = true
		e.setMultiLinkChanged(sessionID(s), true)
		if s.multiLink == 1 {
			e.fireMasterCallback(s.statusLocked())
			if e.OnConfigurationResync != nil {
				e.OnConfigurationResync(s.statusLocked())
			}
		}
	}
}

// _multi_link_status_switch@6632bc calls apmngr_pkt_ac_ipaddr_pkt_send@55a844
// before the ordered master callbacks, including matching-checksum reports.
// General34 selects this ACKed msg7; both public address elements are present,
// and an unavailable address family is encoded as zero by the original AC.
// QueueAP is safe while the reporting session's mutex is held.
func (e *Engine) queueMasterAddresses(ap APStatus) {
	if ap.HasCapability(34) {
		_, err := e.QueueAP(context.Background(), ap, 7, []capwap.Element{
			{Type: 0x1e, Value: e.ControlIP[:]},
			{Type: 0x36, Value: e.ControlIPv6[:]},
		})
		if err != nil {
			e.Events.Event("ap.master_addresses_queue_failed", "ap_id", ap.ID, "error", err.Error())
		}
	}
}

func (e *Engine) fireMasterCallback(ap APStatus, changed ...bool) {
	mismatch := true
	if len(changed) != 0 {
		mismatch = changed[0]
	}
	if e.OnMasterChecksum != nil {
		e.OnMasterChecksum(ap, mismatch)
	}
	if e.OnMaster != nil {
		e.OnMaster(ap)
	}
}

// A repeated stale report stays mismatched until the AC updates its marker.
func (s *Session) multiLinkChecksumChanged(sum [16]byte) bool {
	changed := sum != s.expectedChecksum
	s.multiChecksum, s.multiSumSet = sum, true
	s.multiChanged = changed
	return changed
}

// _multi_link_pkt_wtp_evt_req_listen@664354, capability4 branch. The
// initial link is standby (0); unchanged values always return2.
func (s *Session) evalMultiLink(link *uint32, sum *[16]byte) (uint32, bool) {
	if sum != nil {
		s.multiLinkChecksumChanged(*sum)
	}
	if link == nil {
		return 0, false
	}
	desired := *link
	if desired > 1 { // The original treats every non-master transition as standby.
		desired = 0
	}
	previous := s.multiLink
	s.multiLink, s.multiLinkSet = desired, true
	if desired == previous {
		return 2, true
	}
	if desired == 1 {
		if s.multiChanged {
			return 4, true
		}
		return 3, true
	}
	return 2, true
}

// e.multiMu is deliberately separate from AP mutexes: callback callers
// already hold one AP lock and may inspect controller state here safely.
func (e *Engine) multiLinkChanged(ap string) bool {
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	return e.multiChanged[ap]
}
func (e *Engine) setMultiLinkChanged(ap string, changed bool) {
	if ap == "" {
		return
	}
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	if e.multiChanged == nil {
		e.multiChanged = map[string]bool{}
	}
	if changed {
		e.multiChanged[ap] = true
	} else {
		delete(e.multiChanged, ap)
	}
}
