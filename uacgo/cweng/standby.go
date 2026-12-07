package cweng

import "time"

type standbyAP struct {
	session *Session
	joined  time.Time
}

// add_standby_ap@541afc, standby_ap_list_thread@533c80 and
// standby_ap_list_hash_node@533dac: Join refreshes the timestamp; a 10s
// sweep promotes entries strictly older than245s. Master entry removes them.
func (e *Engine) addStandbyAP(s *Session, now time.Time) {
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	if e.standbyStopped {
		return
	}
	if e.standby == nil {
		e.standby = map[string]standbyAP{}
	}
	e.standby[sessionID(s)] = standbyAP{s, now}
	if e.standbyTimer == nil {
		e.armStandbySweepLocked()
	}
}
func (e *Engine) armStandbySweepLocked() {
	e.standbyGeneration++
	generation := e.standbyGeneration
	e.standbyTimer = time.AfterFunc(10*time.Second, func() { e.sweepStandbyAPs(time.Now(), generation) })
}
func (e *Engine) removeStandbyAP(ap APStatus) {
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	if row, ok := e.standby[ap.ID]; ok && row.session.Created.Equal(ap.ConnectedAt) {
		delete(e.standby, ap.ID)
	}
}
func (e *Engine) sweepStandbyAPs(now time.Time, generation uint64) {
	e.multiMu.Lock()
	if e.standbyStopped || generation != e.standbyGeneration {
		e.multiMu.Unlock()
		return
	}
	e.standbyTimer = nil
	var expired []standbyAP
	for id, row := range e.standby {
		if now.Sub(row.joined) > 245*time.Second {
			expired = append(expired, row)
			delete(e.standby, id)
		}
	}
	if len(e.standby) > 0 {
		e.armStandbySweepLocked()
	}
	e.multiMu.Unlock()
	for _, row := range expired {
		s := row.session
		s.mu.Lock()
		if !s.dead && s.State == StateRun && (!s.multiLinkSet || s.multiLink != 1) {
			s.multiLink, s.multiLinkSet, s.multiChanged = 1, true, true
			e.setMultiLinkChanged(sessionID(s), true)
			e.queueMasterAddresses(s.statusLocked())
			e.observeSessionState(s.statusLocked())
			e.fireMasterCallback(s.statusLocked())
			if e.OnConfigurationResync != nil {
				e.OnConfigurationResync(s.statusLocked())
			}
		}
		s.mu.Unlock()
	}
}
