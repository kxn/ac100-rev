package admin

import (
	"context"
	"fmt"
	"net/netip"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

type APLogConfig struct {
	Enabled       bool   `json:"enabled"`
	Level         uint8  `json:"level"`
	RemoteEnabled bool   `json:"remote_enabled"`
	RemoteLevel   uint8  `json:"remote_level"`
	RemoteServer  string `json:"remote_server"`
	Interval      uint32 `json:"interval_seconds"`
}

type APTelnetConfig struct {
	Enabled bool   `json:"enabled"`
	Port    uint16 `json:"port"`
}

func effectiveAPLog(cfg Config) APLogConfig {
	p := APLogConfig{Enabled: true, Level: 4, RemoteLevel: 4, RemoteServer: "0.0.0.0", Interval: 20}
	if cfg.APLog != nil {
		p = *cfg.APLog
	}
	// apmngr_aplog_config_set overwrites inactive fields, rather than
	// restoring an old remote destination when reporting is re-enabled.
	if !p.Enabled {
		p.Level = 4
	}
	if !p.RemoteEnabled {
		p.RemoteLevel, p.RemoteServer, p.Interval = 4, "0.0.0.0", 20
	}
	return p
}

func validateAPLog(p *APLogConfig) error {
	if p == nil {
		return nil
	}
	if p.Level > 7 || p.RemoteLevel > 7 {
		return fmt.Errorf("AP 日志等级为 0–7")
	}
	if p.RemoteEnabled {
		ip, err := netip.ParseAddr(p.RemoteServer)
		if err != nil || ip.Zone() != "" || p.Interval < 20 || p.Interval > 600 {
			return fmt.Errorf("AP 远程日志需要有效 IP，间隔为 20–600 秒")
		}
	}
	return nil
}

func (p APLogConfig) element() capwap.Element {
	v := capwap.PrivApLogReportPara{A: boolean(p.Enabled), B: p.Level, C: boolean(p.RemoteEnabled), D: p.RemoteLevel, W: p.Interval, Family: 1}
	if ip, err := netip.ParseAddr(p.RemoteServer); err == nil {
		if ip.Is4() {
			v.IP = ip.As4()
		} else {
			v.Family, v.IPv6 = 2, ip.As16()
		}
	}
	return privateSetting(0x60, v.AssembleValue())
}

func effectiveAPTelnet(cfg Config) APTelnetConfig {
	if cfg.Telnet != nil {
		return *cfg.Telnet
	}
	return APTelnetConfig{Port: 23}
}

func telnetElement(enabled bool, port uint16) capwap.Element {
	return privateSetting(0x9f, capwap.PrivTelnetConfig{Enable: boolean(enabled), Port: port}.AssembleValue())
}

func configuredAPTelnet(cfg Config, ap cweng.APStatus) bool {
	o, err := effectiveAPOptions(cfg, ap)
	return err == nil && o.TelnetEnabled != nil && *o.TelnetEnabled
}

func (m *Manager) currentAPTelnetLocked(cfg Config, ap cweng.APStatus) bool {
	if value, exists := m.telnetRuntime[ap.ID]; exists {
		return value
	}
	return configuredAPTelnet(cfg, ap)
}

// The action writes DB206 before RUN/master selection. Only after all
// selected senders succeed does it enqueue SQL for the valid online IDs.
// Offline/failed action bits can therefore differ from durable config.
func (m *Manager) setTelnetActionLocked(id string, enabled bool) (port uint16, deliveries []*runtimeControlDelivery, err error) {
	port = effectiveAPTelnet(m.config).Port
	if m.telnetRuntime == nil {
		m.telnetRuntime = map[string]bool{}
	}
	targets := []string{id}
	if ap, exists := m.known[id]; enabled && exists && ap.HDAPPeerID != nil {
		for peerID, peer := range m.known {
			if peer.EntryID == *ap.HDAPPeerID && peerID != id {
				targets = append(targets, peerID)
				break
			}
		}
	}
	var persistent []string
	for _, target := range targets {
		ap, exists := m.known[target]
		if !exists {
			continue
		}
		m.telnetRuntime[target] = enabled
		if !ap.ConfigurationActive() {
			continue
		}
		ap.ID = target
		if runtimeControlRecipient(ap) && ap.HasCapability(69) {
			delivery, accepted := m.queueRuntimeControlLocked(context.Background(), ap, "telnet-action", struct {
				Enabled bool
				Port    uint16
			}{enabled, port}, []capwap.Element{telnetElement(enabled, port)}, true)
			if delivery != nil {
				deliveries = append(deliveries, delivery)
			}
			if !accepted {
				return port, deliveries, fmt.Errorf("AP %s telnet request was not accepted", target)
			}
		}
		persistent = append(persistent, target)
	}
	if len(persistent) > 0 {
		next := m.config
		next.APProfiles = append([]APProfile(nil), next.APProfiles...)
		for _, target := range persistent {
			found := false
			for i, p := range next.APProfiles {
				if p.AP == target {
					p.Options = cloneOptions(p.Options)
					p.Options.TelnetEnabled = clonePtr(&enabled)
					next.APProfiles[i] = p
					found = true
					break
				}
			}
			if !found {
				next.APProfiles = append(next.APProfiles, APProfile{AP: target, Options: APOptions{TelnetEnabled: clonePtr(&enabled)}})
			}
		}
		err = m.saveManagementFrom(next, managementTelnetAction)
		if err == nil {
			for _, target := range persistent {
				delete(m.telnetRuntime, target)
			}
		}
	}
	return
}

// The live editors are independent producers. They do not replay the base
// management callback, wait for ACKs or cancel accepted RF/WLAN work.
// Manager.mu held; receipt observers attach only after the whole traversal.
func (m *Manager) submitAPManagementEditsLocked(previous Config) {
	cfg := m.config
	oldLog, newLog := effectiveAPLog(previous), effectiveAPLog(cfg)
	oldTelnet, newTelnet := effectiveAPTelnet(previous), effectiveAPTelnet(cfg)
	for id := range m.telnetRuntime {
		if ap, exists := m.known[id]; exists && configuredAPTelnet(previous, ap) != configuredAPTelnet(cfg, ap) {
			delete(m.telnetRuntime, id)
		}
	}
	m.syncAPTraversalLocked(cfg, false)
	var deliveries []*runtimeControlDelivery
	var ledNotifications []func()
	var regionObservers []regionWLANObserver
	// Each AP's native cfg_edit is followed by its independent region
	// editor before advancing to the next AP in a bulk/inheritance edit.
	for _, group := range m.apTraversal.Groups {
		for _, id := range m.apTraversal.Members[group] {
			ap := m.known[id]
			ap.ID = id
			d, n := m.submitLEDConfigurationForAPLocked(previous, ap, time.Now())
			deliveries = append(deliveries, d...)
			ledNotifications = append(ledNotifications, n...)
			d, n, accepted := m.submitAPConfigurationEditsLocked(ap)
			deliveries = append(deliveries, d...)
			ledNotifications = append(ledNotifications, n...)
			if accepted {
				d, o := m.submitRegionEditLocked(previous, ap)
				deliveries = append(deliveries, d...)
				regionObservers = append(regionObservers, o...)
			}
		}
	}
	submit := func(ap cweng.APStatus, kind string, value any, el capwap.Element) {
		delivery, _ := m.queueRuntimeControlLocked(context.Background(), ap, kind, value, []capwap.Element{el}, true)
		if delivery != nil {
			deliveries = append(deliveries, delivery)
		}
	}
	var aps []cweng.APStatus
	for _, group := range m.apTraversal.Groups {
		for _, id := range m.apTraversal.Members[group] {
			ap := m.known[id]
			ap.ID = id
			if ap.ConfigurationActive() && runtimeControlRecipient(ap) {
				aps = append(aps, ap)
			}
		}
	}
	for _, ap := range aps {
		if !ap.HasCapability(100) {
			continue
		}
		before, oldErr := effectiveAPOptions(previous, ap)
		after, newErr := effectiveAPOptions(cfg, ap)
		if oldErr == nil && newErr == nil && after.USB != nil && (before.USB == nil || *before.USB != *after.USB) {
			// Consume the same USB key as the master producer, so a poll
			// cannot replay an already accepted live edit.
			submit(ap, "usb", *after.USB, privateSetting(0xd7, []byte{0, 1, 0, 2, 0, 1, boolean(*after.USB)}))
		}
	}
	if oldLog != newLog {
		for _, ap := range aps {
			if ap.HasCapability(29) {
				submit(ap, "ap-log-edit", newLog, newLog.element())
			}
		}
	}
	// diagnose_global SET applies enable first with the OLD port; a port
	// change is a second full traversal using the NEW enable and port.
	for _, phase := range []struct {
		changed bool
		enabled bool
		port    uint16
	}{
		{oldTelnet.Enabled != newTelnet.Enabled, newTelnet.Enabled, oldTelnet.Port},
		{oldTelnet.Port != newTelnet.Port, newTelnet.Enabled, newTelnet.Port},
	} {
		if !phase.changed {
			continue
		}
		for _, ap := range aps {
			if ap.HasCapability(69) && m.currentAPTelnetLocked(cfg, ap) {
				submit(ap, "telnet-edit", phase, telnetElement(phase.enabled, phase.port))
			}
		}
	}
	for _, ap := range aps {
		if !ap.HasCapability(69) {
			continue
		}
		before, after := configuredAPTelnet(previous, ap), configuredAPTelnet(cfg, ap)
		if before != after {
			// The per-AP action writes the local switch and sends it directly,
			// including an explicit ON while the global switch is off.
			submit(ap, "telnet-edit", struct {
				Enabled bool
				Port    uint16
			}{after, newTelnet.Port}, telnetElement(after, newTelnet.Port))
		}
	}
	if len(deliveries) > 0 || len(ledNotifications) > 0 || len(regionObservers) > 0 {
		go func() {
			finishLEDNotifications(m, deliveries, ledNotifications)
			for _, o := range regionObservers {
				o.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(o.ap, o.flight, err) })
			}
		}()
	}
}
