package admin

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// apmngr_multilink_switch_to_master short-circuits on the immediate native
// sender return, never on an AP response. Keep one immutable receipt owner
// for the represented base/LAG/region stages, including partially accepted
// callbacks. AP-log and telnet read their own global DB inputs. Proxy's
// independent TDCP worker resolves its recipient when dequeuing.
func (m *Manager) applyAPManagement(ctx context.Context, ap cweng.APStatus, cfg Config) error {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current || ctx.Err() != nil {
		return ctx.Err()
	}
	o, prepareError := effectiveAPOptions(cfg, ap)
	o.Mesh = nil // Mesh21 has its own role-aware producer.
	err := m.applyAPManagementBatch(ctx, ap, o, prepareError, generation)
	if err != nil {
		return err
	}
	return m.runAPSchedules(ctx, ap, o)
}

func (m *Manager) applyAPManagementBatch(ctx context.Context, ap cweng.APStatus, o APOptions, prepareError error, generation uint64) error {
	// Region's DB write belongs to its stage, after the preceding senders
	// have accepted. Keep the same inventory -> manager lock order as Join.
	m.inventoryMu.Lock()
	inventoryHeld := true
	defer func() {
		if inventoryHeld {
			m.inventoryMu.Unlock()
		}
	}()
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return nil
	}
	// An edit does not revoke unrelated master producers. Resolve the
	// current AP cfg DB here so an older reconcile snapshot cannot send
	// its pre-edit base block after the serialized live editor returned.
	if row, ok := m.config.APManagementDB[ap.ID]; ok && row.EntryID == ap.EntryID {
		o = replaceAPManagementBlock(o, supportedInheritedOptions(row.Options, ap))
	}
	if row, ok := m.config.APRegionDB[ap.ID]; ok && row.EntryID == ap.EntryID {
		o.RegionCode = clonePtr(&row.Region)
	}
	signature := managementOptionsSignature(o)
	key, version := ap.ID+"/ap-settings", configurationKey(signature, ap.ConnectedAt)
	if m.applied[key] == version {
		var err error
		if prior := m.runtimeControls[key]; prior != nil {
			err = prior.CallbackError
		}
		m.mu.Unlock()
		if err != nil {
			return err
		}
		return nil
	}
	if m.runtimeControls == nil {
		m.runtimeControls = map[string]*runtimeControlSubmission{}
	}
	flight := &runtimeControlSubmission{AP: ap, Version: version}
	m.runtimeControls[key], m.applied[key] = flight, version
	m.dirtyMasterPolicyLocked(ap, generation, "ap-settings", version)
	var deliveries []*runtimeControlDelivery
	submit := func(stage string, elements []capwap.Element, echo *uint8, critical bool) bool {
		var ticket *cweng.CommandTicket
		var err error
		if echo != nil {
			ticket, err = m.engine.QueueEchoInterval(context.WithoutCancel(ctx), ap, *echo)
		} else {
			ticket, err = m.engine.QueueAP(m.itemContext(context.WithoutCancel(ctx), "ap-settings:"+stage), ap, 7, elements)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", stage, err)
			flight.QueueError = errors.Join(flight.QueueError, err)
			if critical {
				flight.CallbackError = err
			}
			return !critical
		}
		flight.Pending++
		deliveries = append(deliveries, &runtimeControlDelivery{Flight: flight, Kind: "ap-settings", Ticket: ticket})
		return true
	}
	if prepareError != nil {
		flight.QueueError, flight.CallbackError = prepareError, prepareError
	} else {
		live := ap
		if db, ok := m.known[ap.ID]; ok {
			live = db
		}
		base := o
		base.LAG, base.RegionCode = nil, nil
		base.USB = nil
		var elements []capwap.Element
		var err error
		if roamingRole(live) != 5 {
			elements, err = managementElements(base, ap)
		}
		if err != nil {
			flight.QueueError, flight.CallbackError = err, err
		} else if len(elements) == 0 || submit("config", elements, nil, true) {
			if len(elements) == 0 || o.EchoSeconds == nil || submit("echo-interval", nil, o.EchoSeconds, true) {
				if runtimeControlRecipient(live) {
					if ap.HasCapability(29) {
						submit("ap-log", []capwap.Element{effectiveAPLog(m.config).element()}, nil, true)
					}
					// Native LAG accidentally returns its creator result even
					// when serv_packet_send failed. Preserve that continuation.
					if flight.CallbackError == nil && o.LAG != nil && ap.HasCapability(71) {
						lag, err := managementElements(APOptions{LAG: o.LAG}, ap)
						if err != nil {
							flight.QueueError, flight.CallbackError = err, err
						} else {
							submit("lag", lag, nil, false)
						}
					}
					if flight.CallbackError == nil && ap.HasCapability(69) {
						telnet := effectiveAPTelnet(m.config)
						enabled := telnet.Enabled && m.currentAPTelnetLocked(m.config, ap)
						// The native global-off wrapper discards send failure.
						submit("telnet", []capwap.Element{telnetElement(enabled, telnet.Port)}, nil, telnet.Enabled)
					}
					if flight.CallbackError == nil && ap.HasCapability(65) {
						region, err := m.masterRegionLocked(live, o)
						if err != nil {
							flight.QueueError, flight.CallbackError = err, err
						} else {
							submit("region", []capwap.Element{privateSetting(0x98, []byte{region})}, nil, true)
						}
					}
				}
			}
		}
	}
	if flight.CallbackError == nil && ap.HasCapability(76) && !(m.engine.ControllerHasCapability(84) && ap.HasCapability(84)) {
		m.queueProxyNotificationLocked(ap.ID)
	}
	flight.Submitted = flight.CallbackError == nil
	state := ApplyStatus{AP: ap.ID, Service: "ap-settings", State: "acknowledged", At: time.Now()}
	if flight.Pending > 0 {
		state.State = "applying"
	}
	if flight.QueueError != nil {
		state.State, state.Error = "blocked", flight.QueueError.Error()
	}
	m.status[key] = state
	err := flight.CallbackError
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	inventoryHeld = false
	for _, delivery := range deliveries {
		m.observeRuntimeControl(delivery)
	}
	if err != nil {
		return err
	}
	return nil
}

func managementOptionsSignature(o APOptions) APOptions {
	o.RegionCode = nil
	o.Mesh, o.TelnetEnabled, o.USB = nil, nil, nil
	o.LED, o.LEDSchedule, o.LEDTimer = nil, nil, nil
	o.NativeLEDValue = nil
	return o
}
