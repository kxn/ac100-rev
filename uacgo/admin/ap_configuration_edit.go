package admin

import (
	"context"
	"reflect"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// Seed the old DB before the desired configuration is durably published.
// A crash before sender acceptance must restart with the old native block.
func (m *Manager) prepareAPManagementDBLocked(next *Config) {
	for id, ap := range m.known {
		ap.ID = id
		oldRequested, e1 := desiredAPOptions(m.config, ap)
		newRequested, e2 := desiredAPOptions(*next, ap)
		if e1 != nil || e2 != nil || reflect.DeepEqual(apManagementBlock(oldRequested), apManagementBlock(newRequested)) {
			continue
		}
		if row, ok := next.APManagementDB[id]; ok && row.EntryID == ap.EntryID {
			continue
		}
		old, _ := effectiveAPOptions(m.config, ap)
		if next.APManagementDB == nil {
			next.APManagementDB = map[string]APManagementRecord{}
		}
		next.APManagementDB[id] = APManagementRecord{EntryID: ap.EntryID, Options: apManagementBlock(old)}
	}
}

// Desired inheritance is separate from the native AP cfg DB: a failed
// cfg_edit sender returns before cfg_set, while an AP rejection arrives
// after cfg_set. Retain that distinction across restart and master replay.
type APManagementRecord struct {
	EntryID uint32    `json:"entry_id"`
	Options APOptions `json:"options"`
}

func apManagementBlock(o APOptions) APOptions {
	return cloneOptions(APOptions{
		EchoSeconds: o.EchoSeconds, EchoMisses: o.EchoMisses,
		ClientKeepAlive: o.ClientKeepAlive, ClientIdle: o.ClientIdle,
		OfflineSelfManage: o.OfflineSelfManage, Account: o.Account, LegacyAccount: o.LegacyAccount,
		Ports: o.Ports, Trunk: o.Trunk, LEDWiFiSync: o.LEDWiFiSync,
		Bluetooth: o.Bluetooth, FitFatButton: o.FitFatButton,
		LED: o.LED, NativeLEDValue: o.NativeLEDValue, LEDSchedule: o.LEDSchedule, LEDTimer: o.LEDTimer,
	})
}

func clearAPManagementBlock(o APOptions) APOptions {
	o.EchoSeconds, o.EchoMisses, o.ClientKeepAlive, o.ClientIdle = nil, nil, nil, nil
	o.OfflineSelfManage, o.Account, o.Ports, o.Trunk = nil, nil, nil, nil
	o.LegacyAccount = nil
	o.LEDWiFiSync, o.Bluetooth, o.FitFatButton = nil, nil, nil
	o.LED, o.NativeLEDValue, o.LEDSchedule, o.LEDTimer = nil, nil, nil, nil
	return o
}

func replaceAPManagementBlock(o, block APOptions) APOptions {
	// Exact replacement preserves nils; inheritance merging would revive a
	// failed writer's desired value for fields absent in the old DB block.
	out := apManagementBlock(block)
	out.TelnetEnabled, out.RFMode, out.USB, out.Mesh = o.TelnetEnabled, o.RFMode, o.USB, o.Mesh
	out.Radios, out.RebootSchedule, out.RegionCode, out.LAG = o.Radios, o.RebootSchedule, o.RegionCode, o.LAG
	return cloneOptions(out)
}

func (m *Manager) setAPManagementBlockLocked(ap cweng.APStatus, o APOptions) {
	m.config.APManagementDB = cloneMap(m.config.APManagementDB)
	m.config.APManagementDB[ap.ID] = APManagementRecord{EntryID: ap.EntryID, Options: apManagementBlock(o)}
}

// Manager.mu serializes every live edit through FIFO acceptance. A live
// cfg_edit submits only the flag1 base producer, never the master callback's
// log/LAG/telnet/region/proxy tail. The base producer itself submits the
// echo-interval event before committing its DB block. No ACK is awaited.
func (m *Manager) submitAPConfigurationEditsLocked() ([]*runtimeControlDelivery, []func()) {
	var deliveries []*runtimeControlDelivery
	var notifications []func()
	for _, group := range m.apTraversal.Groups {
		for _, id := range m.apTraversal.Members[group] {
			ap := m.known[id]
			ap.ID = id
			s := m.ledStates[id]
			if s == nil || s.EntryID != ap.EntryID || s.Edit == nil {
				continue
			}
			block := s.Edit.Block
			var elements []capwap.Element
			var err error
			if roamingRole(ap) != 5 {
				elements, err = managementElementsForEdit(block, ap, true)
			}
			key := id + "/ap-config-edit"
			// Each invocation owns its receipt, even if content later repeats.
			f := &runtimeControlSubmission{AP: ap, Version: configurationKey(struct {
				Config uint64
				At     time.Time
			}{m.config.Version, time.Now()}, ap.ConnectedAt), NativeGlobal: true}
			if m.runtimeControls == nil {
				m.runtimeControls = map[string]*runtimeControlSubmission{}
			}
			m.runtimeControls[key], m.applied[key] = f, f.Version
			state := ApplyStatus{AP: id, Service: "ap-config-edit", State: "acknowledged", At: time.Now()}
			if err == nil && len(elements) > 0 {
				var ticket *cweng.CommandTicket
				ticket, err = m.engine.QueueAP(context.Background(), ap, 7, elements)
				if err == nil {
					f.Pending = 1
					state.State = "applying"
					deliveries = append(deliveries, &runtimeControlDelivery{Flight: f, Kind: "ap-config-edit", Ticket: ticket})
				}
				if err == nil && block.EchoSeconds != nil {
					ticket, err = m.engine.QueueEchoInterval(context.Background(), ap, *block.EchoSeconds)
					if err == nil {
						f.Pending++
						deliveries = append(deliveries, &runtimeControlDelivery{Flight: f, Kind: "ap-config-edit", Ticket: ticket})
					}
				}
			}
			f.Submitted = err == nil
			f.QueueError = err
			if err != nil {
				state.State, state.Error = "blocked", err.Error()
			}
			m.status[key] = state
			d, ns := m.finishLEDBaseEditLocked(ap, err == nil)
			deliveries = append(deliveries, d)
			notifications = append(notifications, ns...)
			// A completed master invocation stays consumed after an edit.
			// A pending/new master entry retains its independent replay.
			if m.applied[id+"/ap-settings"] != "" {
				o, _ := effectiveAPOptions(m.config, ap)
				m.applied[id+"/ap-settings"] = configurationKey(managementOptionsSignature(o), ap.ConnectedAt)
			}
		}
	}
	return deliveries, notifications
}
