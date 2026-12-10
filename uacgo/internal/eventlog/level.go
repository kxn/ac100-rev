package eventlog

import (
	"fmt"
	"strings"
)

// Open retains the library's historical detailed output. The executable sets
// its deployment default explicitly to normal before any producer starts.
func (l *Log) SetLevel(level string) error {
	if level != "normal" && level != "debug" {
		return fmt.Errorf("log level must be normal or debug")
	}
	if !l.Enabled() {
		return fmt.Errorf("event log is not enabled")
	}
	l.normal.Store(level == "normal")
	l.Event("observer.level_changed", "level", level)
	return nil
}

func (l *Log) Level() string {
	if !l.Enabled() {
		return "off"
	}
	if l.normal.Load() {
		return "normal"
	}
	return "debug"
}

func (l *Log) DebugEnabled() bool { return l.Enabled() && !l.normal.Load() }

func normalEvent(event string, fields []any) bool {
	// Failures take precedence over volume filtering, including those emitted
	// by a normally quiet polling or command-completion path.
	values := map[string]any{}
	for i := 0; i+1 < len(fields); i += 2 {
		if k, ok := fields[i].(string); ok {
			values[k] = fields[i+1]
		}
	}
	if v := values["error"]; v != nil && v != "" {
		return true
	}
	if strings.Contains(event, "failed") || strings.HasSuffix(event, "_error") || strings.HasPrefix(event, "observer.") {
		return true
	}
	for _, key := range []string{"state", "outcome"} {
		switch values[key] {
		case "failed", "rejected", "blocked", "failed_recovered":
			return true
		}
	}
	switch event {
	case "client.admission", "client.inventory_admission":
		v, ok := values["result_code"]
		return ok && fmt.Sprint(v) != "0"
	case "pmk.lookup":
		v, ok := values["result"]
		return ok && fmt.Sprint(v) != "0"
	case "roaming.selection_result":
		v, ok := values["selected_count"]
		return ok && fmt.Sprint(v) != "0"
	case "native_model.requested", "native_model.completed", "client.native_snapshot", "ap.system_logs_read", "ap.discovery", "ap.fsm", "ap.lldp", "ap.sensor", "ap.radio_statistics", "capwap.received", "capwap.duplicate", "capwap.ignored", "command.queued", "command.transmit", "command.acknowledgement", "command.response", "command.completed",
		"client.native_rates", "client.native_signal", "client.native_station", "client.rssi_statistics", "client.station_report", "client.statistics",
		"roaming.candidate_input", "roaming.candidate_path", "roaming.decision", "roaming.neighbor_ignored", "roaming.neighbors_ignored", "roaming.pseudo_association", "roaming.rate_estimate", "roaming.rate_unavailable", "roaming.selection_step", "roaming.signal_decode", "roaming.station_ignored", "roaming.station_report", "roaming.trigger", "roaming.trigger_ignored", "roaming.implicit_delete_requested", "roaming.implicit_delete",
		"balance.discovery", "balance.inputs", "balance.decision", "pmk.request", "rrm.measurement_report", "proxy.notification_submitted", "proxy.notification_completed":
		return false
	default:
		return true
	}
}
