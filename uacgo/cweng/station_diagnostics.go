package cweng

import (
	"net"
	"uacgo/capwap"
)

// Only decoded station metadata belongs in the event log. In particular,
// association backfill, PMKs and arbitrary native model values do not.
func (e *Engine) stationReport(ctx *Ctx, req *capwap.ParsedPacket, sink ClientSink, source string, mac [6]byte, radio uint8, wlan uint32, fields ...any) {
	if !e.Events.Enabled() {
		return
	}
	base := []any{"ap_id", sessionID(ctx.Session), "session", ctx.Session.Created, "packet_sequence", req.Control.SeqNum,
		"source", source, "client", net.HardwareAddr(mac[:]).String(), "radio", radio, "wlan", wlan}
	if table, ok := sink.(*ClientTable); ok {
		table.mu.Lock()
		old, known := table.m[mac]
		table.mu.Unlock()
		base = append(base, "previous_known", known, "previous_state", old.State, "previous_ap", old.APID,
			"previous_session", old.Connection, "previous_radio", old.RadioID, "previous_wlan", old.WLANID,
			"previous_connected_at", old.ConnectedAt, "previous_seen_at", old.Seen,
			"matches_current_location", known && old.State == "connected" && old.APID == sessionID(ctx.Session) && old.RadioID == radio && old.WLANID == wlan)
	}
	e.Events.Event("client.station_report", append(base, fields...)...)
}

func (e *Engine) stationParseError(ctx *Ctx, req *capwap.ParsedPacket, source string, size int, err error) {
	e.Events.Event("client.station_parse_error", "ap_id", sessionID(ctx.Session), "session", ctx.Session.Created,
		"packet_sequence", req.Control.SeqNum, "source", source, "bytes", size, "error", errorText(err))
}
