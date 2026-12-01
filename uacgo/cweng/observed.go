package cweng

import (
	"context"
	"encoding/binary"
	"strings"
	"time"
	"uacgo/capwap"
)

// RadioStatus contains AP observations, separate from requested configuration.
// Private 0x25: cw_priv_ap_res_info_parse @0x5a6f6c, radio/mode/channel/power;
// names verified by rdmngr_capwap_callback_wtp_event_request_listen @0x6143f0.
type RadioStatus struct {
	Radio   uint8     `json:"radio_id"`
	Mode    uint8     `json:"mode"`
	Channel uint8     `json:"channel"`
	Power   uint16    `json:"power_dbm"`
	Seen    time.Time `json:"last_seen"`
}
type ReportedSSID struct {
	Radio uint8     `json:"radio_id"`
	SSID  string    `json:"ssid"`
	Seen  time.Time `json:"last_seen"`
}

type ChannelScanReport struct {
	ReceivedAt time.Time                  `json:"received_at"`
	Channels   []capwap.ChannelScanSample `json:"channels"`
}

type RRMReport struct {
	Radio      uint8             `json:"radio_id"`
	Mode       uint8             `json:"mode"`
	ReceivedAt time.Time         `json:"received_at"`
	Neighbors  []capwap.RrmNeigh `json:"neighbors"`
}

func privateElements(p *capwap.ParsedPacket, visit func(uint16, []byte)) {
	for _, el := range p.Elements {
		if el.Type != 0x25 || len(el.Value) < 6 {
			continue
		}
		for b := el.Value[6:]; len(b) >= 4; {
			typ := binary.BigEndian.Uint16(b)
			n := int(binary.BigEndian.Uint16(b[2:]))
			if n > len(b)-4 {
				// 3007 V4 firmware advertises private 0x49 as 108 bytes but
				// sends the 101-byte V4 struct. cw_priv_sta_pmk_req_parse
				// @0x5c7288 ignores the TLV length and reads 101 fields; keep
				// that wire tolerance instead of dropping the PMK request.
				if typ == 0x49 && len(b)-4 >= 101 {
					n = len(b) - 4
				} else {
					break
				}
			}
			visit(typ, b[4:4+n])
			b = b[4+n:]
		}
	}
}

func (e *Engine) RegisterObservationHandlers() {
	e.Register(9, 65, "v6_rrm_neighbors", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(privatePacketForTypes(req, []uint16{0x5d}), func(typ uint16, b []byte) {
			if typ != 0x5d {
				return
			}
			if p, err := capwap.ParsePrivRrmNeighsList(b); err == nil {
				if ctx.Session.rrmReports == nil {
					ctx.Session.rrmReports = map[uint8]RRMReport{}
				}
				ctx.Session.rrmReports[p.A] = RRMReport{Radio: p.A, Mode: p.B, ReceivedAt: time.Now(), Neighbors: p.Neighs}
				if e.OnRRMReport != nil {
					e.OnRRMReport(sessionID(ctx.Session), ctx.Session.Created, *p)
				}
			}
		})
		return true
	})
	observe := func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(req, func(typ uint16, b []byte) {
			if ctx.Session.apEntry != nil {
				if typ == 0x7f {
					ctx.Session.apEntry.linkageTable = append([]byte{}, b...)
					refreshRadioLinkage(ctx.Session.apEntry)
					return
				}
				if typ == 0x90 {
					ctx.Session.apEntry.linkageControl = append([]byte{}, b...)
					refreshRadioLinkage(ctx.Session.apEntry)
					return
				}
				if typ == 0xbb {
					if modes, err := ParseRadioModes(b); err == nil {
						ctx.Session.apEntry.RadioModes = modes
					}
					return
				}
				if typ == 0xbc {
					if mode, err := parseRadioModeState(b); err == nil {
						ctx.Session.apEntry.RadioMode = mode
					}
					return
				}
			}
			if typ == 0x76 {
				if report, err := updateMeshReport(ctx.Session.meshReport, b); err == nil {
					ctx.Session.meshReport = report
				}
				return
			}
			if typ == 0xc8 && ctx.Session.apEntry != nil {
				if rows, err := capwap.ParseVendorList(b); err == nil {
					for _, r := range rows {
						if r.Type == 12 {
							if ports, err := parsePortCapabilities(r.Value); err == nil {
								ctx.Session.apEntry.Ports = ports
							}
						}
					}
				}
				return
			}
			if typ == 0x9c {
				if rows, err := capwap.ParseChannelScanReport(b); err == nil {
					ctx.Session.channelScan = &ChannelScanReport{ReceivedAt: time.Now(), Channels: rows}
				}
				return
			}
			if typ == 0xca {
				if report, err := parseARPScan(b); err == nil {
					ctx.Session.arpScan = report
				}
				return
			}
			if typ == 0xce && ctx.Session.apEntry != nil {
				if p, err := capwap.ParseEDCAPresets(b); err == nil {
					ctx.Session.apEntry.EDCAPresets = p
				}
				return
			}
			if typ != 0x25 || len(b) != 5 || b[0] == 0 || b[0] >= 32 {
				return
			}
			s := ctx.Session
			if s.radioStatus == nil {
				s.radioStatus = map[uint8]RadioStatus{}
			}
			s.radioStatus[b[0]] = RadioStatus{Radio: b[0], Mode: b[1], Channel: b[2], Power: binary.BigEndian.Uint16(b[3:]), Seen: time.Now()}
			if e.OnRadioObservation != nil {
				e.OnRadioObservation(sessionID(s), s.Created, s.radioStatus[b[0]])
			}
		})
		return true
	}
	e.Register(9, 120, "lldp_report", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x68 {
				return
			}
			r, err := capwap.ParsePrivLLDPReport(b)
			if err != nil {
				return
			}
			if e.OnLLDP != nil {
				e.OnLLDP(sessionID(ctx.Session), ctx.Session.Created, *r)
			}
		})
		return true
	})
	// ac_sub_device_report_pkt_wtp_event_req_listen @0x50df74, msg9
	// priority 120.  0xa5 is the two-way passthrough general-info request.
	e.Register(9, 120, "sub_device_passthrough", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(privatePacketForTypes(req, []uint16{0xa5}), func(typ uint16, b []byte) {
			if typ != 0xa5 {
				return
			}
			info, err := capwap.ParsePrivPassthrough(b)
			if err == nil && e.OnPassthrough != nil {
				e.OnPassthrough(sessionID(ctx.Session), ctx.Session.Created, info)
			}
		})
		return true
	})
	// ac_sub_device_report_pkt_echo_req_listen @0x50ed78, msg13 priority
	// 120. The vendor compares the AP clock with its own and, past the
	// threshold, sends CAPWAP msg7 carrying vendor 0x83 TDCP JSON.
	e.Register(13, 120, "ap_time_sync", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(privatePacketForTypes(req, []uint16{0x8d}), func(typ uint16, b []byte) {
			if typ != 0x8d {
				return
			}
			sync, err := capwap.ParsePrivTimeSync(b)
			if err != nil {
				return
			}
			now := uint32(time.Now().Unix())
			var skew uint32
			if now > sync.APTime {
				skew = now - sync.APTime
			} else {
				skew = sync.APTime - now
			}
			if skew <= sync.Threshold {
				return
			}
			if e.OnAPTimeDrift != nil {
				e.OnAPTimeDrift(sessionID(ctx.Session), ctx.Session.Created, sync, skew)
			}
			s := ctx.Session
			if s.apEntry == nil || !s.apEntry.HasCapability(49) {
				return
			}
			seq := e.tdcpSeq.Add(1)
			if seq == 0 {
				seq = e.tdcpSeq.Add(1)
			}
			body := timeSyncJSON(time.Now())
			var raw []byte
			raw = binary.BigEndian.AppendUint32(raw, seq)
			raw = binary.BigEndian.AppendUint32(raw, uint32(len(body)))
			raw = append(raw, 0) // 0 = one-way, do not install an RPC waiter
			raw = append(raw, body...)
			el := capwap.Element{Type: 0x0025, Value: capwap.VendorEnvelopeValue(0x12345678, 0x83,
				[]capwap.PrivElementValue{{Type: 0x83, Value: raw}})}
			if _, err := e.QueueAP(context.Background(), s.statusLocked(), 7, []capwap.Element{el}); err != nil {
				e.Events.Context(context.Background(), "tdcp.time_sync_failed", "ap_id", sessionID(s), "error", errorText(err))
				return
			}
			e.Events.Context(context.Background(), "tdcp.time_sync_sent", "ap_id", sessionID(s), "transaction", seq)
		})
		return true
	})
	// _multi_link_pkt_wtp_evt_req_listen @0x664354, priority 100.  The
	// response code depends on the multi-link state machine, which uacgo does
	// not mirror yet; expose the parsed request without inventing a reply.
	e.Register(9, 100, "multi_link_request", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if ctx.Session.apEntry == nil {
			// The original listener rejects multi-link events for an AP that is
			// not in apmngr_db; a CAPWAP session without an AP entry is the same
			// condition.
			return true
		}
		apID := sessionID(ctx.Session)
		if e.multiLinkChanged(apID) {
			ctx.Session.multiChanged = true
		}
		defer e.setMultiLinkChanged(apID, ctx.Session.multiChanged)
		var link *uint32
		var sum *[16]byte
		privateElements(privatePacketForTypes(req, []uint16{0x40, 0x41}), func(typ uint16, b []byte) {
			switch typ {
			case 0x40:
				if v, err := capwap.ParsePrivAPSwitchLink(b); err == nil {
					link = &v
				}
			case 0x41:
				if v, err := capwap.ParsePrivAPConfigChecksum(b); err == nil {
					sum = &v
				}
			}
		})
		if !ctx.Session.apEntry.HasCapability(4) && !ctx.Session.apEntry.HasCapability(51) {
			// _multi_link_pkt_wtp_evt_req_listen @0x664354 only answers when
			// the AP entry has 0x250 bit 4 or 0x254 bit 19 set.
			if sum != nil {
				ctx.Session.multiLinkChecksumChanged(*sum)
			}
			return true
		}
		var checksumChanged *bool
		if link == nil && sum != nil {
			changed := ctx.Session.multiLinkChecksumChanged(*sum)
			checksumChanged = &changed
		}
		code, haveCode := ctx.Session.evalMultiLink(link, sum)
		if (link != nil || sum != nil) && e.OnMultiLink != nil {
			e.OnMultiLink(sessionID(ctx.Session), ctx.Session.Created, link, sum)
		}
		if e.MultiLinkResult != nil {
			if c, ok := e.MultiLinkResult(sessionID(ctx.Session), link, sum); ok {
				code, haveCode = c, true
			}
		}
		if haveCode {
			v := []byte{byte(code >> 24), byte(code >> 16), byte(code >> 8), byte(code)}
			rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x0025,
				Value: capwap.VendorEnvelopeValue(0x12345678, 0x40,
					[]capwap.PrivElementValue{{Type: 0x40, Value: v}})})
		}
		if checksumChanged != nil {
			b := byte(0)
			if *checksumChanged {
				b = 1
			}
			rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x0025,
				Value: capwap.VendorEnvelopeValue(0x12345678, 0x85,
					[]capwap.PrivElementValue{{Type: 0x85, Value: []byte{b}}})})
		}
		return true
	})
	// _audit_client_pkt_wtp_event_listener @0x50aab8, priority 80.
	e.Register(9, 80, "audit_sniffing", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(privatePacketForTypes(req, []uint16{0x6e}), func(typ uint16, b []byte) {
			if typ != 0x6e {
				return
			}
			stats, err := capwap.ParsePrivSniffingStatistics(b)
			if err == nil && e.OnSniffingStats != nil {
				e.OnSniffingStats(sessionID(ctx.Session), ctx.Session.Created, stats)
			}
		})
		return true
	})
	e.Register(9, 120, "ap_log", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x5f {
				return
			}
			l, err := capwap.ParsePrivApLog(b)
			if err != nil {
				return
			}
			if e.OnAPLog != nil {
				e.OnAPLog(sessionID(ctx.Session), ctx.Session.Created, *l)
			}
		})
		return true
	})
	e.Register(9, 90, "radio_observations", observe)
	e.Register(8, 90, "configuration_observations", observe)
	e.Register(5, 90, "configure_observations", observe)
	// V4's single roam listener processes PMK, trigger, then the first9c.
	// An explicit priority keeps that policy order independent of which
	// public registration helper an embedding controller calls first.
	e.Register(9, 90, "high_performance_scan", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if b, ok := firstPrivateElement(req, 0x9c); ok && e.OnChannelScan != nil {
			if rows, err := capwap.ParseChannelScanReport(b); err == nil {
				e.OnChannelScan(sessionID(ctx.Session), ctx.Session.Created, rows)
			}
		}
		return true
	})
	e.Register(5, 101, "reported_ssids", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		privateElements(req, func(typ uint16, b []byte) {
			if typ != 0x1e {
				return
			}
			list, err := capwap.ParsePrivWlanList(b)
			if err != nil || int(list.B) != len(list.Entries) {
				return
			}
			rows := []ReportedSSID{}
			for _, row := range list.Entries {
				rows = append(rows, ReportedSSID{Radio: row.RadioID, SSID: strings.TrimRight(string(row.SSID), "\x00"), Seen: time.Now()})
			}
			ctx.Session.reportedSSIDs = rows
		})
		return true
	})
}

func firstPrivateElement(p *capwap.ParsedPacket, typ uint16) ([]byte, bool) {
	var value []byte
	found := false
	privateElements(p, func(t uint16, b []byte) {
		if t == typ && !found {
			value = b
			found = true
		}
	})
	return value, found
}
func privatePacketForTypes(p *capwap.ParsedPacket, types []uint16) *capwap.ParsedPacket {
	out := *p
	out.Elements = nil
	for _, typ := range types {
		if b, ok := firstPrivateElement(p, typ); ok {
			out.Elements = append(out.Elements, capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, typ, []capwap.PrivElementValue{{Type: typ, Value: b}})})
		}
	}
	return &out
}

// _uac_wsta_pkt_wtp_event_listener @74a4b0 chooses a single lifecycle
// element by type priority, independently of its position in the packet.
// The V4 listener checks 0x33, then 0x34, then private 2/0x8a/3/0x4d.  Public
// 0x21 is the result code, never an RSSI report.
func stationEventPacket(p *capwap.ParsedPacket) *capwap.ParsedPacket {
	for _, typ := range []uint16{0x33, 0x34} {
		for _, el := range p.Elements {
			if el.Type != typ {
				continue
			}
			out := *p
			out.Elements = []capwap.Element{el}
			return &out
		}
	}
	for _, typ := range []uint16{2, 0x8a, 3, 0x4d} {
		if _, ok := firstPrivateElement(p, typ); ok {
			return privatePacketForTypes(p, []uint16{typ})
		}
	}
	out := *p
	out.Elements = nil
	return &out
}

// multiLinkChecksumChanged updates and reports whether the 0x41 checksum
// differs from the last one. Caller holds s.mu.
func (s *Session) multiLinkChecksumChanged(sum [16]byte) bool {
	changed := !s.multiSumSet || sum != s.multiChecksum
	s.multiChecksum, s.multiSumSet = sum, true
	s.multiChanged = changed
	return changed
}

// evalMultiLink mirrors the reply part of
// _multi_link_pkt_wtp_evt_req_listen@0x664354 for the common 0x40 case:
// unchanged -> 2, switch to master -> 3, switch to standby -> 2, and a
// changed 0x41 checksum while staying on the same link -> 4.
func (s *Session) evalMultiLink(link *uint32, sum *[16]byte) (uint32, bool) {
	// Caller (handleSessionPacket) holds s.mu for the whole dispatch.
	if link == nil {
		if sum != nil {
			s.multiLinkChecksumChanged(*sum)
		}
		return 0, false
	}
	desired := *link
	if sum != nil {
		s.multiLinkChecksumChanged(*sum)
	}
	if !s.multiLinkSet {
		s.multiLink, s.multiLinkSet = desired, true
		return 2, true
	}
	if desired != s.multiLink {
		s.multiLink = desired
		if desired == 1 {
			// The original returns 4 when the stored config-changed flag is
			// set at the moment of switching to master, then clears it.
			if s.multiChanged {
				s.multiChanged = false
				return 4, true
			}
			return 3, true
		}
		s.multiChanged = false
		return 2, true
	}
	if s.multiChanged {
		s.multiChanged = false
		return 4, true
	}
	return 2, true
}

// multiLinkChanged persists g_multi_link_config_changed_array across CAPWAP
// sessions; the original array is indexed by AP id and survives disconnect.
func (e *Engine) multiLinkChanged(ap string) bool {
	if ap == "" {
		return false
	}
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	return e.multiChanged[ap]
}

func (e *Engine) setMultiLinkChanged(ap string, changed bool) {
	if ap == "" {
		return
	}
	e.multiMu.Lock()
	defer e.multiMu.Unlock()
	if e.multiChanged == nil {
		e.multiChanged = map[string]bool{}
	}
	if changed {
		e.multiChanged[ap] = true
	} else {
		delete(e.multiChanged, ap)
	}
}
