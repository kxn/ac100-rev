package admin

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"reflect"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type apLEDTimerEvent struct {
	Due       time.Time
	Operation uint8
}

// Configured(+1b8), Status(+288), Sent(+28c) and the next timer operation
// (+294) are distinct DB values. ACKs never write any of them.
type apLEDState struct {
	EntryID    uint32
	Configured uint32
	Status     uint8
	Run        uint8
	Sent       bool
	Sequence   uint64
	Timer      *apLEDTimerEvent
	Profile    APOptions // The native LED DB view, committed after base acceptance.
	Edit       *apLEDConfigEdit
}

type apLEDConfigEdit struct {
	Profile                APOptions
	Block                  APOptions
	Configured             uint32
	ModeEvent, PlanChanged bool
}

func ledProfile(o APOptions) APOptions {
	return cloneOptions(APOptions{LEDWiFiSync: o.LEDWiFiSync, LEDTimer: o.LEDTimer, LEDSchedule: o.LEDSchedule})
}
func sameLEDPlan(a, b APOptions) bool {
	if a.LEDTimer != nil || b.LEDTimer != nil {
		return reflect.DeepEqual(a.LEDTimer, b.LEDTimer)
	}
	return reflect.DeepEqual(a.LEDSchedule, b.LEDSchedule)
}

// RF/WLAN, region, USB, telnet and LAG writers have their own DB setters;
// they cannot overwrite an action's configured LED byte. Compare the
// represented AP config block, rather than every APOptions field.
func ledBaseVersion(o APOptions, ap cweng.APStatus) string {
	o.Radios, o.RFMode, o.Mesh, o.USB, o.LAG, o.RegionCode = nil, nil, nil, nil, nil, nil
	o.LED, o.NativeLEDValue, o.LEDSchedule, o.LEDTimer, o.RebootSchedule = nil, nil, nil, nil, nil
	if ap.HasCapability(42) && o.LEDWiFiSync == nil {
		off := false
		o.LEDWiFiSync = &off
	}
	elements, err := managementElementsForEdit(o, ap, true)
	return configurationKey(struct {
		Elements []capwap.Element
		Error    string
	}{elements, fmt.Sprint(err)}, time.Time{})
}

func ledOperation(on bool) uint8 {
	if on {
		return 1
	}
	return 2
}

func configuredLEDValue(o APOptions) uint32 {
	if o.NativeLEDValue != nil {
		return *o.NativeLEDValue
	}
	if o.LED != nil {
		return uint32(boolean(*o.LED))
	}
	return 1
}

func ledRunState(ap cweng.APStatus) uint8 {
	if ap.Online {
		return 2
	}
	switch ap.State {
	case "DATE_CHECK", "DATE_CHECK_TO_RUN":
		return 2 // No AP-manager ent0 occurred.
	case "JOIN_FINISH", "IMAGE_DATA", "CONFIGURE":
		return 1
	}
	return 0
}

func ledMasterLink(ap cweng.APStatus) bool {
	if ap.MultiLinkSet {
		return ap.MultiLink == 1
	}
	return ap.Online && !ap.HasCapability(4) && !ap.HasCapability(51) && !(ap.Encapsulated && ap.ProductType == 1)
}

func ledActionRecipient(ap cweng.APStatus, s *apLEDState) bool {
	return (s.Run == 2 || s.Run == 3) && ledMasterLink(ap)
}

func ledPlanEnabled(o APOptions) bool {
	if o.LEDTimer != nil {
		return o.LEDTimer.Enabled
	}
	return o.LEDSchedule != nil && o.LEDSchedule.Enabled
}

func (m *Manager) ledStateLocked(ap cweng.APStatus, o APOptions) *apLEDState {
	if m.ledStates == nil {
		m.ledStates = map[string]*apLEDState{}
	}
	s := m.ledStates[ap.ID]
	if s == nil || s.EntryID != ap.EntryID {
		s = &apLEDState{EntryID: ap.EntryID, Configured: configuredLEDValue(o), Run: ledRunState(ap), Profile: ledProfile(o)}
		m.ledStates[ap.ID] = s
	}
	return s
}

func (m *Manager) wakeLEDTimersLocked() {
	select {
	case m.ledWake <- struct{}{}:
	default:
	}
}

func (m *Manager) armLEDPlanLocked(s *apLEDState, o APOptions, now time.Time) bool {
	s.Timer = nil
	on, op, delay := s.Configured != 0, uint8(0), time.Duration(0)
	if o.LEDTimer != nil && o.LEDTimer.Enabled {
		on, op, delay = nativeLEDPlan(*o.LEDTimer, now)
	} else if o.LEDTimer == nil && o.LEDSchedule != nil && o.LEDSchedule.Enabled {
		on, op, delay = windowLEDPlan(o.LEDSchedule, now)
	}
	if op != 0 {
		s.Timer = &apLEDTimerEvent{Due: now.Add(delay), Operation: op}
	}
	m.wakeLEDTimersLocked()
	return on
}

func ledSyncEnabled(ap cweng.APStatus, o APOptions) bool {
	return ap.HasCapability(42) && o.LEDWiFiSync != nil && *o.LEDWiFiSync
}

func (m *Manager) ledWiFiClosedLocked(ap cweng.APStatus) bool {
	s := m.ledStates[ap.ID]
	if s == nil || s.EntryID != ap.EntryID || s.Status != 2 || !ledActionRecipient(ap, s) {
		return false
	}
	return ledSyncEnabled(ap, s.Profile)
}

func (m *Manager) ledAssociationAllowed(event cweng.ClientEvent) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.ledWiFiClosedLocked(m.known[event.APID])
}

// Event6's wstation callback synchronously frees DB membership, with a nil
// delete-packet callback. Apply its PMK/statistics listeners under this lock;
// publish the deferred ClientTable notifications after releasing it.
func (m *Manager) ledEventLocked(ap cweng.APStatus, now time.Time) func() {
	m.event("ap.led_wifi_changed", "ap_id", ap.ID, "session", ap.ConnectedAt)
	if m.clients == nil {
		return nil
	}
	events, notify := m.clients.DisableAPDeferred(ap.ID, ap.ConnectedAt, now)
	for _, e := range events {
		m.observePMKTransitionLocked(e)
	}
	return notify
}

// The LED sender selects all AP roles (maskffffffff), unlike the other
// management runtime controls. Receipt ownership is per immutable attempt.
func (m *Manager) queueLEDLocked(ap cweng.APStatus, s *apLEDState, value uint32) (*runtimeControlDelivery, error) {
	s.Sequence++
	key := ap.ID + "/led"
	version := configurationKey(s.Sequence, ap.ConnectedAt)
	f := &runtimeControlSubmission{AP: ap, Version: version, NativeGlobal: true}
	if m.runtimeControls == nil {
		m.runtimeControls = map[string]*runtimeControlSubmission{}
	}
	m.runtimeControls[key], m.applied[key] = f, version
	ticket, err := m.engine.QueueAP(context.Background(), ap, 7, []capwap.Element{privateSetting(0x39, binary.BigEndian.AppendUint32(nil, value))})
	status := ApplyStatus{AP: ap.ID, Service: "led", State: "applying", At: time.Now()}
	if err != nil {
		f.QueueError = err
		status.State, status.Error = "blocked", err.Error()
		m.status[key] = status
		return nil, err
	}
	f.Submitted, f.Pending = true, 1
	m.status[key] = status
	return &runtimeControlDelivery{Flight: f, Kind: "led", Ticket: ticket}, nil
}

// apmngr_ap_led_update writes the configured bool before recipient checks,
// then updates RUN's status only after submission succeeds. The sent bit is
// owned by Echo/standby, not by this action or its ACK.
func (m *Manager) updateLEDLocked(ap cweng.APStatus, o APOptions, on bool, now time.Time) (*runtimeControlDelivery, func(), error) {
	s := m.ledStateLocked(ap, o)
	o = s.Profile
	if !ledPlanEnabled(o) {
		s.Configured = uint32(boolean(on))
	}
	op := ledOperation(on)
	if s.Status == 0 || s.Status == op || !ledActionRecipient(ap, s) {
		return nil, nil, nil
	}
	delivery, err := m.queueLEDLocked(ap, s, uint32(boolean(on)))
	if err != nil {
		return delivery, nil, err
	}
	s.Status = op
	var notify func()
	if !on && ledSyncEnabled(ap, o) {
		notify = m.ledEventLocked(ap, now)
	}
	return delivery, notify, nil
}

func finishLEDNotifications(m *Manager, deliveries []*runtimeControlDelivery, notifications []func()) {
	for _, notify := range notifications {
		if notify != nil {
			notify()
		}
	}
	for _, delivery := range deliveries {
		m.observeRuntimeControl(delivery)
	}
}

func (m *Manager) observeLEDEcho(id string, connection time.Time, reported uint32) {
	m.observeLEDEchoAt(id, connection, reported, time.Now())
}

func (m *Manager) observeLEDEchoAt(id string, connection time.Time, reported uint32, now time.Time) {
	m.mu.Lock()
	ap, ok := m.known[id]
	if !ok || !ap.ConnectedAt.Equal(connection) {
		m.mu.Unlock()
		return
	}
	o, err := effectiveAPOptions(m.config, ap)
	if err != nil {
		m.mu.Unlock()
		return
	}
	s := m.ledStateLocked(ap, o)
	o = s.Profile
	ap.LEDStatus = reported
	m.known[id] = ap
	var deliveries []*runtimeControlDelivery
	var notify func()
	if !s.Sent && ledMasterLink(ap) {
		value := s.Configured
		if ledPlanEnabled(o) {
			value = uint32(boolean(m.armLEDPlanLocked(s, o, now)))
		}
		d, _ := m.queueLEDLocked(ap, s, value)
		deliveries = append(deliveries, d)
		// The first-echo path ignores the sender's return, then writes
		// sent/status even if enqueue failed. Later echoes do not retry.
		s.Sent, s.Status = true, ledOperation(value != 0)
		if value == 0 && ledSyncEnabled(ap, o) {
			notify = m.ledEventLocked(ap, now)
		}
	} else if roamingRole(ap) != 7 {
		before := s.Status
		s.Status = ledOperation(reported != 0)
		if before != s.Status && ledSyncEnabled(ap, o) {
			notify = m.ledEventLocked(ap, now)
		}
	}
	m.mu.Unlock()
	finishLEDNotifications(m, deliveries, []func(){notify})
}

// Status0 clears sent/status/timer. Standby only clears sent, leaving a DB
// timer alive; a later expiry resolves the current AP DB slot/transport.
func (m *Manager) updateLEDLifecycleLocked(before, after cweng.APStatus) {
	s := m.ledStates[after.ID]
	if s == nil {
		return
	}
	if s.EntryID != after.EntryID {
		delete(m.ledStates, after.ID)
		m.wakeLEDTimersLocked()
		return
	}
	if !before.ConnectedAt.Equal(after.ConnectedAt) || ledRunState(after) == 0 {
		s.Status, s.Sent, s.Timer, s.Edit = 0, false, nil, nil
		s.Run = ledRunState(after)
		m.wakeLEDTimersLocked()
	} else {
		s.Run = ledRunState(after)
		if ledMasterLink(before) && after.MultiLinkSet && after.MultiLink != 1 {
			s.Sent = false
		}
	}
}

// The AP config's timer comparison is nine bytes starting at +17c. Changing
// only the configured LED value does not itself call the LED sender.
func (m *Manager) submitLEDConfigurationLocked(previous Config) ([]*runtimeControlDelivery, []func()) {
	return m.submitLEDConfigurationAtLocked(previous, time.Now())
}

func (m *Manager) submitLEDConfigurationAtLocked(previous Config, now time.Time) ([]*runtimeControlDelivery, []func()) {
	var deliveries []*runtimeControlDelivery
	var notifications []func()
	for _, group := range m.apTraversal.Groups {
		for _, id := range m.apTraversal.Members[group] {
			ap := m.known[id]
			ap.ID = id
			d, ns := m.submitLEDConfigurationForAPLocked(previous, ap, now)
			deliveries = append(deliveries, d...)
			notifications = append(notifications, ns...)
		}
	}
	return deliveries, notifications
}

func (m *Manager) submitLEDConfigurationForAPLocked(previous Config, ap cweng.APStatus, now time.Time) ([]*runtimeControlDelivery, []func()) {
	var deliveries []*runtimeControlDelivery
	var notifications []func()
	before, e1 := effectiveAPOptions(previous, ap)
	requestedBefore, _ := desiredAPOptions(previous, ap)
	after, e2 := desiredAPOptions(m.config, ap)
	if e1 != nil || e2 != nil {
		return nil, nil
	}
	if reflect.DeepEqual(apManagementBlock(requestedBefore), apManagementBlock(after)) {
		return nil, nil
	}
	ledChanged := configuredLEDValue(before) != configuredLEDValue(after)
	planChanged := !sameLEDPlan(before, after)
	modeChanged := ledSyncEnabled(ap, before) != ledSyncEnabled(ap, after)
	baseChanged := ledBaseVersion(before, ap) != ledBaseVersion(after, ap)
	if !ledChanged && !planChanged && !modeChanged && !baseChanged {
		return nil, nil
	}
	s := m.ledStateLocked(ap, before)
	edit := &apLEDConfigEdit{Profile: ledProfile(after), Block: apManagementBlock(after), Configured: configuredLEDValue(after), PlanChanged: !sameLEDPlan(s.Profile, after), ModeEvent: !ledSyncEnabled(ap, s.Profile) && ledSyncEnabled(ap, after) && s.Sent && s.Status == 2}
	if baseChanged && ledMasterLink(ap) && s.Run != 0 {
		m.setAPManagementBlockLocked(ap, before)
		s.Edit = edit
		return nil, nil // Keep the old LED DB until base submission succeeds.
	}
	d, ns := m.applyLEDConfigEditLocked(ap, s, edit, now)
	deliveries = append(deliveries, d)
	notifications = append(notifications, ns...)
	return deliveries, notifications
}

// A live cfg edit's mode notification precedes its timer-plan update, and
// neither runs on a failed base submission. This is separate from AP ACKs.
func (m *Manager) finishLEDBaseEditLocked(ap cweng.APStatus, accepted bool) (*runtimeControlDelivery, []func()) {
	return m.finishLEDBaseEditAtLocked(ap, accepted, time.Now())
}

func (m *Manager) finishLEDBaseEditAtLocked(ap cweng.APStatus, accepted bool, now time.Time) (*runtimeControlDelivery, []func()) {
	s := m.ledStates[ap.ID]
	if s == nil || s.EntryID != ap.EntryID {
		return nil, nil
	}
	edit := s.Edit
	s.Edit = nil
	if !accepted || edit == nil {
		return nil, nil
	}
	return m.applyLEDConfigEditLocked(ap, s, edit, now)
}

func (m *Manager) applyLEDConfigEditLocked(ap cweng.APStatus, s *apLEDState, edit *apLEDConfigEdit, now time.Time) (*runtimeControlDelivery, []func()) {
	var notifications []func()
	if edit.ModeEvent && ledMasterLink(ap) && s.Run != 0 {
		notifications = append(notifications, m.ledEventLocked(ap, now))
	}
	s.Profile, s.Configured = edit.Profile, edit.Configured
	m.setAPManagementBlockLocked(ap, edit.Block)
	if edit.PlanChanged && ledMasterLink(ap) && s.Run != 0 {
		on := m.armLEDPlanLocked(s, s.Profile, now)
		d, n, _ := m.updateLEDLocked(ap, s.Profile, on, now)
		notifications = append(notifications, n)
		return d, notifications
	}
	return nil, notifications
}

func (m *Manager) ledActionHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		On bool `json:"on"`
	}
	if err := decodeManagement(w, r, &body); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	m.mu.Lock()
	ap, ok := m.known[r.PathValue("id")]
	var d *runtimeControlDelivery
	var n func()
	var err error
	if !ok {
		err = fmt.Errorf("AP 不存在")
	} else {
		o, e := effectiveAPOptions(m.config, ap)
		err = e
		if err == nil {
			d, n, err = m.updateLEDLocked(ap, o, body.On, time.Now())
		}
	}
	m.mu.Unlock()
	finishLEDNotifications(m, []*runtimeControlDelivery{d}, []func(){n})
	if err != nil {
		jsonReply(w, 502, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 202, map[string]any{"ok": true, "status": "submitted", "on": body.On})
}
