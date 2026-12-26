package admin

import (
	"context"
	"uacgo/capwap"
)

type modeBroadcastCall struct {
	Group, AP, Kind string
	Result          int // Native foreach callback result:0 or1, never a late AP ACK.
	CommandID       uint64
}

type modeBroadcast struct {
	Mode                   int
	Calls                  []modeBroadcastCall
	ModeResult, RoamResult int
	Result, Failures       int
}

// wireless_network_mode_change_handle performs two complete group/AP
// traversals synchronously after storing the mode. Each wrapper converts a
// send failure to1; foreach continues and only2 stops traversal. The outer
// producer checks -1, so these per-AP failures do not skip the57 phase.
// Manager.mu stays held across both phases; ACK observers run separately.
func (m *Manager) broadcastModeChangeLocked() {
	cfg := m.config
	m.syncAPTraversalLocked(cfg, false)
	event := &modeBroadcast{Mode: actualMobilityMode(cfg)}
	m.modeBroadcast = event
	var deliveries []*runtimeControlDelivery
	for _, kind := range []string{"roaming-mode", "roaming"} {
		phaseResult := 0
		for _, group := range m.apTraversal.Groups {
			groupResult := 0
			for _, id := range m.apTraversal.Members[group] {
				ap, exists := m.known[id]
				if !exists || !runtimeControlRecipient(ap) {
					continue
				}
				ap.ID = id
				call := modeBroadcastCall{Group: group, AP: id, Kind: kind}
				capability := 25
				if kind == "roaming-mode" {
					capability = 72
				}
				if ap.ConfigurationActive() && ap.HasCapability(capability) {
					var value any
					var elements []capwap.Element
					if kind == "roaming-mode" {
						silence := effectiveRoamSilence(cfg.Mobility)
						value = struct {
							Mode    int
							Silence RoamSilence
						}{event.Mode, silence}
						elements = []capwap.Element{privateSetting(0x9d, capwap.PrivSilenceParams{A: silence.Count, B: silence.Seconds}.AssembleValue())}
					} else {
						parameters := roamingParametersFor(id, cfg)
						value, elements = parameters, []capwap.Element{privateZeroHeaderSetting(0x57, parameters.wire())}
					}
					delivery, accepted := m.queueRuntimeControlLocked(context.Background(), ap, kind, value, elements, true)
					if delivery != nil {
						deliveries = append(deliveries, delivery)
						call.CommandID = delivery.Ticket.ID
					}
					if !accepted {
						call.Result = 1
						event.Failures++
					}
				}
				groupResult = call.Result
				event.Calls = append(event.Calls, call)
				m.event("mode.broadcast_callback", "mode", event.Mode, "group", group, "ap_id", id, "callback", kind, "native_result", call.Result, "command_id", call.CommandID)
			}
			phaseResult = groupResult // Native foreach returns the last group's result, including empty groups.
		}
		if kind == "roaming-mode" {
			event.ModeResult = phaseResult
		} else {
			event.RoamResult = phaseResult
		}
	}
	// Neither actual wrapper returns-1, even when its sender failed.
	event.Result = 0
	m.event("mode.broadcast_completed", "mode", event.Mode, "native_result", event.Result, "queue_failures", event.Failures)
	go func() {
		for _, delivery := range deliveries {
			m.observeRuntimeControl(delivery)
		}
	}()
}
