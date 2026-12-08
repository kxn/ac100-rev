package cweng

import (
	"context"
	"fmt"
	"time"
)

// ForgetAPDatabase mirrors AP-manager removal while retaining the pinned
// transport for already submitted commands and the final Reset transaction.
// It takes no session mutex and is safe under the Manager callback lock.
// New observations from a replacement connection cannot be deleted by an
// older AP snapshot. A later Join creates an ordinary fresh database entry.
func (e *Engine) ForgetAPDatabase(ap APStatus) bool {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	row, exists := e.meshAPs[ap.ID]
	if exists && row.AP.ConnectedAt.After(ap.ConnectedAt) {
		return false
	}
	e.markAPDatabaseDeletedLocked(ap)
	delete(e.meshAPs, ap.ID)
	if timer := e.meshRoamTimers[ap.ID]; timer != nil {
		timer.Stop()
		delete(e.meshRoamTimers, ap.ID)
		e.meshRoamGeneration[ap.ID]++
	}
	for _, child := range e.meshAPsInPAPOrderLocked() {
		id := child.AP.ID
		if child.Parent != ap.ID {
			continue
		}
		if row.Root != "" && row.Root != ap.ID {
			child.Parent = row.Root
		} else {
			child.Parent, child.Root, child.Orphan = "", "", true
		}
		e.meshPAPVersion++
		child.PAPVersion = e.meshPAPVersion
		e.meshAPs[id] = child
	}
	e.meshChildren = map[string]map[string]struct{}{}
	for id, child := range e.meshAPs {
		child.Root = e.meshRootLocked(id)
		e.meshAPs[id] = child
		if child.Parent != "" && !child.Orphan {
			if e.meshChildren[child.Parent] == nil {
				e.meshChildren[child.Parent] = map[string]struct{}{}
			}
			e.meshChildren[child.Parent][id] = struct{}{}
		}
	}
	return true
}

func (e *Engine) BeginAPDatabaseDelete(ap APStatus) bool {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	if row, ok := e.meshAPs[ap.ID]; ok && row.AP.ConnectedAt.After(ap.ConnectedAt) {
		return false
	}
	e.markAPDatabaseDeletedLocked(ap)
	return true
}

// A deleted command-only transport is not an AP entry. A fresh Join on the
// same CAP must replace it without waiting for the old Reset ACK/timeout.
// removeSession compares pointers so its eventual completion cannot remove
// the newly registered child at the same transport key.
func (e *Engine) retireDeletedMeshSession(parent *Session, id string) {
	e.mu.Lock()
	s := e.sessions[parent.sessionKey()+"/mesh/"+id]
	e.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		if s.databaseDeleted.Load() {
			s.teardown()
		}
		s.mu.Unlock()
	}
}

func (e *Engine) markAPDatabaseDeletedLocked(ap APStatus) {
	if e.meshDeletedEpochs == nil {
		e.meshDeletedEpochs = map[string]time.Time{}
	}
	if !e.meshDeletedEpochs[ap.ID].After(ap.ConnectedAt) {
		e.meshDeletedEpochs[ap.ID] = ap.ConnectedAt
	}
	s := ap.liveSession
	if s == nil {
		if row, ok := e.meshAPs[ap.ID]; ok && row.AP.ConnectedAt.Equal(ap.ConnectedAt) {
			s = row.AP.liveSession
		}
	}
	if s != nil && s.Created.Equal(ap.ConnectedAt) {
		e.outboundMu.Lock()
		s.databaseDeleted.Store(true)
		e.outboundMu.Unlock()
	}
}

// Role5's native address selector uses its running master CAP even when
// the logical child has no online AP-manager row. Keep a command-only
// sidecar to match the forwarded Reset ACK; it is never an AP DB entry.
func (e *Engine) QueueDeletedMeshReset(ctx context.Context, cap APStatus, mac string, epoch time.Time) (*CommandTicket, error) {
	parent := cap.liveSession
	if parent == nil || !parent.Created.Equal(cap.ConnectedAt) {
		return nil, fmt.Errorf("Mesh CAP has no matching live transport")
	}
	s := newSession(parent.Addr, e.acData)
	s.meshParent, s.Created, s.State = parent, epoch, StateRun
	s.apEntry = &APEntry{MAC: mac, MeshParent: cap.ID, ProductType: 1}
	s.databaseDeleted.Store(true)
	s.transportGeneration = parent.transportGeneration
	s.onTeardown, s.onDelete = e.removeSession, e.removeSession
	key := s.sessionKey()
	created := false
	e.mu.Lock()
	if existing := e.sessions[key]; existing != nil {
		if !existing.databaseDeleted.Load() || !existing.Created.Equal(epoch) {
			e.mu.Unlock()
			return nil, fmt.Errorf("Mesh child transport superseded")
		}
		s = existing
	} else {
		e.sessions[key] = s
		created = true
	}
	e.mu.Unlock()
	ticket, err := e.QueueAP(ctx, APStatus{ID: mac, ConnectedAt: epoch, liveSession: s}, MsgReset, nil)
	if ticket == nil && !created {
		// A failed submission did not take ownership of this transport.
		// Keep older accepted FIFO work alive, as for direct AP deletion.
		return nil, err
	}
	go func() {
		if ticket != nil {
			_, _ = ticket.Wait(context.Background())
		}
		s.mu.Lock()
		s.teardown()
		s.mu.Unlock()
	}()
	return ticket, err
}
