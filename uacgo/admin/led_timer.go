package admin

import (
	"context"
	"time"
)

func (m *Manager) fireLEDTimersLocked(now time.Time) ([]*runtimeControlDelivery, []func()) {
	var deliveries []*runtimeControlDelivery
	var notifications []func()
	for id, s := range m.ledStates {
		event := s.Timer
		if event == nil || now.Before(event.Due) {
			continue
		}
		s.Timer = nil
		ap, ok := m.known[id]
		if !ok || ap.EntryID != s.EntryID {
			continue
		}
		o := s.Profile
		d, n, _ := m.updateLEDLocked(ap, o, event.Operation == 1, now)
		deliveries = append(deliveries, d)
		notifications = append(notifications, n)
		// Native timer handler rearms unconditionally, even on send failure
		// or standby and even if a standby edit disabled the plan meanwhile.
		if o.LEDTimer != nil {
			_, op, delay := nativeLEDPlan(*o.LEDTimer, now)
			s.Timer = &apLEDTimerEvent{Due: now.Add(delay), Operation: op}
		} else {
			m.armLEDPlanLocked(s, o, now)
		}
	}
	return deliveries, notifications
}

func (m *Manager) ledSystemTimeChangedLocked(now time.Time) ([]*runtimeControlDelivery, []func()) {
	m.syncAPTraversalLocked(m.config, false)
	var deliveries []*runtimeControlDelivery
	var notifications []func()
	for _, group := range m.apTraversal.Groups {
		for _, id := range m.apTraversal.Members[group] {
			ap := m.known[id]
			if !ledMasterLink(ap) || !runtimeControlRecipient(ap) {
				continue
			}
			o, err := effectiveAPOptions(m.config, ap)
			if err != nil {
				continue
			}
			s := m.ledStateLocked(ap, o)
			o = s.Profile
			if !ledPlanEnabled(o) {
				continue
			}
			if s.Run == 0 {
				continue
			}
			on := m.armLEDPlanLocked(s, o, now)
			d, n, _ := m.updateLEDLocked(ap, o, on, now)
			deliveries = append(deliveries, d)
			notifications = append(notifications, n)
		}
	}
	return deliveries, notifications
}

// The original systime callback replans every active master entry. Hosts
// embedding Manager can forward their clock-change event here; the timer
// worker additionally detects wall-clock steps against Go's monotonic clock.
func (m *Manager) NotifySystemTimeChanged() {
	m.mu.Lock()
	d, n := m.ledSystemTimeChangedLocked(time.Now())
	m.mu.Unlock()
	finishLEDNotifications(m, d, n)
}

func (m *Manager) runLEDTimers(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()
	clockCheck := time.NewTicker(time.Second)
	defer clockCheck.Stop()
	last := time.Now()
	for {
		m.mu.Lock()
		var due time.Time
		for _, s := range m.ledStates {
			if s.Timer != nil && (due.IsZero() || s.Timer.Due.Before(due)) {
				due = s.Timer.Due
			}
		}
		m.mu.Unlock()
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		var wake <-chan time.Time
		if !due.IsZero() {
			timer.Reset(max(0, time.Until(due)))
			wake = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-m.ledWake:
		case <-wake:
			m.mu.Lock()
			// Go's timer channel carries the scheduled firing time. The
			// original handler calls time/localtime when it actually runs,
			// after waiting for any earlier config/event work to finish.
			d, n := m.fireLEDTimersLocked(time.Now())
			m.mu.Unlock()
			finishLEDNotifications(m, d, n)
		case <-clockCheck.C:
			now := time.Now()
			step := now.Round(0).Sub(last.Round(0)) - now.Sub(last)
			last = now
			if step >= time.Second || step <= -time.Second {
				m.mu.Lock()
				d, n := m.ledSystemTimeChangedLocked(time.Now())
				m.mu.Unlock()
				finishLEDNotifications(m, d, n)
			}
		}
	}
}
