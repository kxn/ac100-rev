package cweng

import (
	"uacgo/capwap"
)

// Private control-plane plumbing: apdb negotiation listener and the
// statistics/roaming control senders.

// ApdbSink receives the capability blob an AP self-reports in private
// element 0x51 (registry.tsv: apdb_pkt_init registers msg 1/3 at priority
// 0x100=256 — _apdb_pkt_discover_req_listen/_apdb_pkt_join_req_listen).
type ApdbSink interface {
	ApdbInfo(session *Session, info capwap.PrivApdbInfo)
}

// ApdbInfo stores the AP's private 0x51 capability blob on the session. The
// listener runs under handleSessionPacket, which already holds Session.mu.
func (e *Engine) ApdbInfo(s *Session, info capwap.PrivApdbInfo) {
	if s == nil {
		return
	}
	s.apdbInfo = append([]byte(nil), info...)
}

// RegisterApdbHandlers wires the msg 1 and msg 3 listeners that pull 0x51
// out of discovery/join requests. Runs first (priority 256) like the vendor.
func (e *Engine) RegisterApdbHandlers(sink ApdbSink) {
	handler := func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) {
			return true
		}
		info, ok := firstPrivateElement(req, 0x51)
		if !ok || len(info) < 16 {
			return true
		}
		if e.apdb != nil {
			if err := e.apdb.learnPacket(req, info); err != nil {
				setStationResult(rsp, 1)
				e.Events.Event("apdb.negotiation_failed", "error", err.Error())
				return true
			}
		}
		sink.ApdbInfo(ctx.Session, capwap.PrivApdbInfo(info))
		return true
	}
	e.Register(capwap.MsgDiscoveryRequest, 256, "apdb_discover", handler)
	e.Register(MsgJoin, 256, "apdb_join", handler)
}

// SendStatsControl mirrors cw_priv_statistics_control (0x55, 9 bytes):
// u8×3 + BE16×3 — the AC's statistics polling parameters.
func (e *Engine) SendStatsControl(s *Session, c capwap.PrivStatisticsControl) error {
	return e.sendACRequest(s, capwap.MsgConfigurationUpdateRequest,
		capwap.PrivElementValue{Type: 0x55, Value: c.AssembleValue()})
}

// SendRoamingControl mirrors cw_priv_roaming_control (0x57, 36 bytes):
// 36 raw parameter bytes — the AC's roaming control push.
func (e *Engine) SendRoamingControl(s *Session, c capwap.PrivRoamingControl) error {
	return e.sendACRequest(s, capwap.MsgConfigurationUpdateRequest,
		capwap.PrivElementValue{Type: 0x57, Value: c.AssembleValue()})
}

// SendStateReportPeriod mirrors cw_priv_stat_prd (0x0c-private, 8 bytes):
// two BE32 report-period words.
func (e *Engine) SendStateReportPeriod(s *Session, c capwap.PrivStatPrd) error {
	return e.sendACRequest(s, capwap.MsgConfigurationUpdateRequest,
		capwap.PrivElementValue{Type: 0x0c, Value: c.AssembleValue()})
}
