package admin

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// Native live callbacks collect and assemble their payload before returning.
// Keep each callback, including A->empty->A, independently of later DB edits,
// master epochs and the per-AP ordinary reconciliation worker.
type multicastEvent struct {
	ID            uint64
	AP            cweng.APStatus
	Kind, Version string
	Elements      []capwap.Element
	Next          int
}

func (m *Manager) multicastRecipientsLocked() []cweng.APStatus {
	var aps []cweng.APStatus
	for id, ap := range m.known {
		if ap.ID == "" {
			ap.ID = id
		}
		if multicastRecipient(ap) {
			aps = append(aps, ap)
		}
	}

	return aps
}

func (m *Manager) appendMulticastEventLocked(ap cweng.APStatus, kind, version string, elements []capwap.Element) *multicastEvent {
	m.multicastEventID++
	e := &multicastEvent{ID: m.multicastEventID, AP: ap, Kind: kind, Version: version, Elements: elements}
	m.multicastEvents = append(m.multicastEvents, e)
	m.wakeConfiguration() // Identical-value native callback intents still execute.
	return e
}

func (m *Manager) finishMulticastEventLocked(e *multicastEvent) {
	changes := m.multicastChanges
	if e.Kind == "multicast-parameters" {
		changes = m.multicastParamChanges
	}
	if changes[e.AP.ID].Event == e.ID {
		delete(changes, e.AP.ID)
	}
}

func (m *Manager) clearMulticastSessionEventsLocked(id string, connection time.Time) {
	m.multicastEvents = slices.DeleteFunc(m.multicastEvents, func(e *multicastEvent) bool {
		return e.AP.ID == id && (connection.IsZero() || e.AP.ConnectedAt.Equal(connection))
	})
}

// The per-AP native callback recalculates the DB after successful submission;
// that source is independent of the collector's already-copied packet bytes.
// inventoryMu and mu held. Only the marker timer can own the returned delivery.
func (m *Manager) multicastEventChecksumLocked(ctx context.Context, e *multicastEvent) *checksumDelivery {
	ap := e.AP
	generation := m.masterPolicyGenerations[ap.ID]
	if !m.masterPolicyCurrentLocked(ap, generation) {
		return nil
	}
	m.dirtyMasterPolicyLocked(ap, generation, e.Kind, e.Version)
	if !ap.SupportsConfigurationChecksum() {
		return nil
	}
	cfg := effectiveRadioConfig(m.config, ap)
	cfg.Services = wlanPolicyServices(cfg.Services)
	revision := m.batchRevision[ap.ID]
	version := configurationKey(configurationCommitSnapshot{cfg, ap.ConnectedAt, revision}, ap.ConnectedAt)
	delivery, _ := m.submitChecksumCommitLocked(ctx, ap, cfg, m.config, generation, revision, version, true, time.Time{})
	return delivery
}

// Drain all captured recipients in producer order, rather than letting
// concurrently running per-AP batches reorder siblings sharing a Mesh root.
// Queue acceptance does not wait for ACK. An unavailable root retains only its
// unsent suffix; other APs continue. Connection changes discard old recipients,
// never redirecting an old command into a new CAP session.
func (m *Manager) dispatchMulticastEvents(ctx context.Context) []*multicastGroupDelivery {
	if ctx.Err() != nil {
		return nil
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	var groups []*multicastGroupDelivery
	var checksums []*checksumDelivery
	var remaining []*multicastEvent
	blocked := map[string]bool{}
	for _, e := range m.multicastEvents {
		if ctx.Err() != nil || blocked[e.AP.ID] {
			remaining = append(remaining, e)
			continue
		}
		current, known := m.known[e.AP.ID]
		if !known || !current.ConnectedAt.Equal(e.AP.ConnectedAt) || !current.Online || current.State != "RUN" {
			m.finishMulticastEventLocked(e)
			continue
		}
		var group *multicastGroupDelivery
		for e.Next < len(e.Elements) {
			element := e.Elements[e.Next]
			var err error
			if e.Kind == "multicast-groups" {
				group = m.queueMulticastGroupPayloadLocked(ctx, e.AP, element.Value[10:], e.Version)
				err = group.Error
				groups = append(groups, group)
			} else {
				_, err = m.engine.QueueAP(ctx, e.AP, 7, []capwap.Element{element})
				if err == nil {
					typ := binary.BigEndian.Uint16(element.Value[6:])
					m.applied[e.AP.ID+"/"+fmt.Sprintf("multicast-parameters:%d", typ)] = configurationKey(element, e.AP.ConnectedAt)
				}
			}
			if err != nil {
				m.event("multicast.event_submission_failed", "ap_id", e.AP.ID, "event_id", e.ID, "kind", e.Kind, "error", err.Error())
				blocked[e.AP.ID] = true
				break
			}
			e.Next++
		}
		if e.Next != len(e.Elements) {
			remaining = append(remaining, e)
			continue
		}
		delivery := m.multicastEventChecksumLocked(ctx, e)
		if group != nil {
			group.Checksum = delivery
		} else if delivery != nil {
			checksums = append(checksums, delivery)
		}
		m.finishMulticastEventLocked(e)
	}
	m.multicastEvents = remaining
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	for _, d := range groups {
		m.observeMulticastGroupDelivery(d)
	}
	for _, d := range checksums {
		m.observeChecksumDelivery(d)
	}
	return groups
}
