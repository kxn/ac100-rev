package admin

import (
	"time"
	"uacgo/cweng"
)

// Native RF DB bytes +4c/+4e. They advance on sender acceptance, not ACK.
// Join resets operation but preserves an existing reinit byte.
type radioOperation struct {
	Connection time.Time
	EntryID    uint32
	Reinit     bool
	Operation  uint8
}

func (m *Manager) radioOperationLocked(ap cweng.APStatus, radio uint8, enabled bool) *radioOperation {
	if m.radioOperations == nil {
		m.radioOperations = map[radioSlot]*radioOperation{}
	}
	key := radioSlot{ap.ID, radio}
	p := m.radioOperations[key]
	if p == nil || p.EntryID != ap.EntryID {
		p = &radioOperation{EntryID: ap.EntryID}
		m.radioOperations[key] = p
	}
	if !p.Connection.Equal(ap.ConnectedAt) || p.Operation == 0 {
		p.Connection = ap.ConnectedAt
		p.Operation = 4
		if enabled {
			p.Operation = 3
		}
	}
	return p
}

func (p *radioOperation) prepare(enabled bool) uint8 {
	if enabled && p.Operation == 3 {
		p.Operation = 1
	}
	if !enabled && p.Operation == 4 {
		p.Operation = 2
	}
	return p.Operation
}

func (p *radioOperation) accepted(operation uint8) {
	if operation == 1 {
		p.Reinit = false
		p.Operation = 4
	}
	if operation == 2 {
		p.Operation = 3
		if p.Reinit {
			p.Operation = 1
		}
	}
}

func (p *radioOperation) matching(enabled bool) {
	p.Operation = 3
	if enabled {
		p.Operation = 4
	}
}

func (m *Manager) initializeRadioOperationsForJoinLocked(cfg Config, ap cweng.APStatus) {
	for _, c := range ap.Capabilities {
		p := m.radioOperationLocked(ap, c.RadioID, !radioDisabled(cfg, ap.ID, c.RadioID))
		p.Operation = 4
		if !radioDisabled(cfg, ap.ID, c.RadioID) {
			p.Operation = 3
		}
	}
}
