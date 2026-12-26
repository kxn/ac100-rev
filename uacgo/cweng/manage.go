package cweng

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
	"uacgo/capwap"
	"uacgo/internal/eventlog"
)

type APStatus struct {
	RadioFeatureDefaults *RadioFeatureDefaults `json:"radio_feature_defaults,omitempty"` // This Join's b2, independent of cached model views.

	InventoryOnly       bool    `json:"inventory_only,omitempty"` // restored identity, no AP capability observation
	HDAPPairReported    bool    `json:"hdap_pair_reported,omitempty"`
	HDAPPeerMAC         string  `json:"hdap_peer_mac,omitempty"`
	HDAPDirection       uint32  `json:"hdap_direction,omitempty"`
	HDAPModel           bool    `json:"hdap_model,omitempty"`
	HDAPPeerID          *uint32 `json:"hdap_peer_id,omitempty"`
	HDAPBaseID          uint32  `json:"hdap_base_id,omitempty"`
	enteringRun         bool    // explicit ent1 publication, including DATA_CHECK recovery
	ModelID             uint32  `json:"model_id"`
	ProductType         uint8   `json:"product_type"`
	MeshDevice          bool    `json:"mesh_device"`
	liveSession         *Session
	EntryID             uint32                   `json:"entry_id"`
	VAPStatistics       []capwap.APVAPStatistics `json:"vap_statistics"`
	RadioStatistics     []RadioStatistics        `json:"radio_statistics"`
	ProtectionLimits    map[string]int           `json:"protection_limits,omitempty"`
	RadioLinkage        *RadioLinkage            `json:"radio_linkage,omitempty"`
	MeshParent          string                   `json:"mesh_parent,omitempty"`
	MeshPAP             string                   `json:"mesh_pap,omitempty"` // Physical uplink; MeshParent remains AP-manager CAP ownership.
	MeshPAPKnown        bool                     `json:"mesh_pap_known,omitempty"`
	MeshPAPVersion      uint64                   `json:"-"` // Runtime Mesh DB insertion/reparent order.
	MeshOrphan          bool                     `json:"mesh_orphan,omitempty"`
	Encapsulated        bool                     `json:"encapsulated,omitempty"`
	RadioModes          []RadioMode              `json:"radio_modes"`
	RadioMode           *RadioModeState          `json:"radio_mode,omitempty"`
	Mesh                *MeshReport              `json:"mesh,omitempty"`
	Ports               []PortCapability         `json:"ports"`
	ExtWirePhys         int                      `json:"downlink_port_count"`
	SupportTrunk        bool                     `json:"support_trunk"`
	LEDStatus           uint32                   `json:"led_status"`
	ChannelScan         *ChannelScanReport       `json:"channel_scan,omitempty"`
	ARPScan             *ARPScanReport           `json:"arp_scan,omitempty"`
	HardwareID          string                   `json:"hardware_id"`
	FirmwareID          string                   `json:"firmware_id"`
	BlockedFirmware     []string                 `json:"blocked_firmware_ids"`
	VapInfoList         capwap.PrivVapInfoList   `json:"vap_info_list,omitempty"`
	VapParent           string                   `json:"vap_parent,omitempty"`
	SoftwareVersion     string                   `json:"software_version"`
	RRMReports          []RRMReport              `json:"rrm_reports"`
	EDCAPresets         *capwap.EDCAPresets      `json:"edca_presets,omitempty"`
	GeneralCapabilities []uint32                 `json:"general_capabilities"`
	SubCapabilities     map[uint16]uint32        `json:"sub_capabilities"`
	Features            map[string]bool          `json:"features"`
	Telemetry           *WirelessTelemetry       `json:"wireless_telemetry,omitempty"`
	RadioStatus         []RadioStatus            `json:"radio_status"`
	ReportedSSIDs       []ReportedSSID           `json:"reported_ssids"`
	Capabilities        []RadioCapability        `json:"capabilities"`
	HardwareVersion     string                   `json:"hardware_version"`
	ID                  string                   `json:"id"`
	Name                string                   `json:"name"`
	Model               string                   `json:"model"`
	MAC                 string                   `json:"mac"`
	Address             string                   `json:"address"`
	LocalIP             string                   `json:"local_ip"`
	Serial              string                   `json:"serial"`
	Location            string                   `json:"location"`
	ReportedName        string                   `json:"reported_name,omitempty"`
	ReportedLocation    string                   `json:"reported_location,omitempty"`
	MeshPolicyEnabled   bool                     `json:"mesh_policy_enabled"`
	State               string                   `json:"state"`
	Online              bool                     `json:"online"`
	Radios              int                      `json:"radios"`
	ConnectedAt         time.Time                `json:"connected_at"`
	LastSeen            time.Time                `json:"last_seen"`
	MeshPolicyMask      uint32                   `json:"mesh_policy_mask,omitempty"`
	MeshPolicy          uint32                   `json:"mesh_policy,omitempty"`
	MeshChildren        []string                 `json:"mesh_children,omitempty"`
	MultiLink           uint32                   `json:"multi_link,omitempty"`
	MultiLinkSet        bool                     `json:"multi_link_set,omitempty"`
	MultiLinkChecksum   string                   `json:"multi_link_checksum,omitempty"`
	MeshEnabled         bool                     `json:"mesh_enabled,omitempty"`
	APDBInfo            []byte                   `json:"apdb_info,omitempty"`
	MeshEnabledSet      bool                     `json:"mesh_enabled_set,omitempty"`
}

func sessionID(s *Session) string {
	if s == nil {
		return ""
	}
	if s.apEntry != nil {
		if s.apEntry.MAC != "" {
			return s.apEntry.MAC
		}
		if s.apEntry.Serial != "" {
			return s.apEntry.Serial
		}
	}
	return s.Addr.String()
}
func (e *Engine) sessionList() []*Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*Session, 0, len(e.sessions))
	for _, s := range e.sessions {
		out = append(out, s)
	}
	return out
}

// OnlineAPs reads only liveness, without cloning telemetry and capabilities.
func (e *Engine) OnlineAPs() map[string]bool {
	out := make(map[string]bool)
	for _, s := range e.sessionList() {
		s.mu.Lock()
		if !s.databaseDeleted.Load() {
			out[sessionID(s)] = s.State == StateRun && !s.dead
		}
		s.mu.Unlock()
	}
	return out
}

func (e *Engine) APs() []APStatus {
	out := []APStatus{}
	for _, s := range e.sessionList() {
		s.mu.Lock()
		v := s.statusLocked()
		s.mu.Unlock()
		v = e.meshRadioObservation(v)
		v = e.RegionRFModelView(v)
		if s.databaseDeleted.Load() {
			continue
		}
		if kept := e.meshChildrenFor(v.ID); len(kept) > 0 {
			seen := make(map[string]struct{}, len(v.MeshChildren)+len(kept))
			for _, child := range v.MeshChildren {
				seen[child] = struct{}{}
			}
			for _, child := range kept {
				seen[child] = struct{}{}
			}
			v.MeshChildren = v.MeshChildren[:0]
			for child := range seen {
				v.MeshChildren = append(v.MeshChildren, child)
			}
			sort.Strings(v.MeshChildren)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func (e *Engine) findAP(id string) *Session {
	for _, s := range e.sessionList() {
		s.mu.Lock()
		match := sessionID(s) == id && !s.dead && !s.databaseDeleted.Load()
		s.mu.Unlock()
		if match {
			return s
		}
	}
	return nil
}

type CommandResult struct {
	Status   string  `json:"status"`
	Type     uint32  `json:"message_type"`
	Sequence uint8   `json:"sequence"`
	Result   *uint32 `json:"result_code,omitempty"`
}

// A matched response can reject a setting without failing the CAP transport.
// Native ac_msg_handle still drains dependent packets and producer callbacks.
type CommandRejectedError struct{ Code uint32 }

func (e *CommandRejectedError) Error() string {
	return fmt.Sprintf("AP rejected command: result %d", e.Code)
}

// Joins may contain several rejected packets. Never treat a transport/session
// failure mixed into the same error as a recoverable negative response.
func IsCommandRejection(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := err.(*CommandRejectedError); ok {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !IsCommandRejection(child) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return IsCommandRejection(wrapped.Unwrap())
	}
	return false
}

type pendingCommand struct {
	received bool
	done     chan CommandResult
}

type sessionContextKey struct{}
type sessionReference struct {
	id        string
	connected time.Time
}

// PinAP keeps a reconciliation batch on the connection whose capabilities and
// identity were inspected. Reconnection requires a fresh batch and snapshot.
func PinAP(ctx context.Context, ap APStatus) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, sessionReference{ap.ID, ap.ConnectedAt})
}

func (e *Engine) requestSession(ctx context.Context, s *Session, kind uint32, elements []capwap.Element) (CommandResult, error) {
	if kind%2 == 0 || !(kind == 7 || kind == 15 || kind == 17 || kind == 21 || kind == 23 || kind == 25 || kind == capwap.MsgIe1) {
		return CommandResult{}, fmt.Errorf("unsupported AC request type %d", kind)
	}
	p, err := capwap.NewParsedPacket(kind)
	if err != nil {
		return CommandResult{}, err
	}
	if ref, ok := ctx.Value(sessionContextKey{}).(sessionReference); ok && (!s.Created.Equal(ref.connected)) {
		return CommandResult{}, errors.New("AP session changed; reconciliation must restart")
	}
	return e.requestOnSession(ctx, s, p, elements)
}

// Request waits for the matching AP response. A successful socket write alone
// never produces an acknowledged status. Retries retain the CAPWAP sequence.
func (e *Engine) Request(ctx context.Context, id string, kind uint32, elements []capwap.Element) (CommandResult, error) {
	s := e.findAP(id)
	if s == nil {
		return CommandResult{}, errors.New("AP is offline")
	}
	return e.requestSession(eventlog.With(ctx, "request_ap", id), s, kind, elements)
}

// Send transmits one AC message without a response or a pending-command
// slot. Vendor _uac_wsta_implicit_del_cb sends 0x5a with serv_packet_send's
// no-response mode (serv_packet_send(..., 0)); routing it through Request
// would hold the AP queue for the full ACK timeout. Send waits for delivery;
// callbacks holding the session lock must use QueueSendAP instead.
func (e *Engine) Send(ctx context.Context, id string, kind uint32, elements []capwap.Element) error {
	if kind%2 == 0 || !(kind == 7 || kind == 15 || kind == 17 || kind == 21 || kind == 23 || kind == 25 || kind == capwap.MsgIe1) {
		return fmt.Errorf("unsupported AC request type %d", kind)
	}
	s := e.findAP(id)
	if s == nil {
		return errors.New("AP is offline")
	}
	p, err := capwap.NewParsedPacket(kind)
	if err != nil {
		return err
	}
	ticket, err := e.queuePacket(eventlog.With(ctx, "send_ap", id), s, p, elements, false)
	if err != nil {
		return err
	}
	_, err = ticket.Wait(ctx)
	return err
}

func (e *Engine) sendOnSession(ctx context.Context, s *Session, p *capwap.ParsedPacket, elements []capwap.Element) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root := s.transportRoot()
	root.mu.Lock()
	if root.commandGate == nil {
		root.commandGate = make(chan struct{}, 1)
	}
	gate := root.commandGate
	root.mu.Unlock()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closed:
		return errors.New("AP session closed")
	case <-root.closed:
		return errors.New("AP transport closed")
	}
	s.mu.Lock()
	if s.dead {
		s.mu.Unlock()
		return errors.New("AP session closed")
	}
	if err := s.processEvent(&Event{ID: EventSendPktCheck, MsgType: p.Control.MsgType}); err != nil {
		s.mu.Unlock()
		return err
	}
	if ref, ok := ctx.Value(sessionContextKey{}).(sessionReference); ok && ref.id != sessionID(s) {
		s.mu.Unlock()
		return errors.New("AP identity changed")
	}
	if ref, ok := ctx.Value(sessionContextKey{}).(sessionReference); ok && !ref.connected.Equal(s.Created) {
		s.mu.Unlock()
		return errors.New("AP session changed")
	}
	if root != s {
		root.mu.Lock()
		if err := root.processEvent(&Event{ID: EventSendPktCheck, MsgType: meshTransportMessageType(p.Control.MsgType)}); err != nil {
			root.mu.Unlock()
			s.mu.Unlock()
			return err
		}
	}
	seq := root.OutSeq + 1
	if seq == 0 {
		seq = 1
	}
	root.OutSeq = seq
	if root != s {
		root.mu.Unlock()
	}
	s.OutSeq = seq
	p.Control.SeqNum = seq
	p.Elements = elements
	packet := p.Assemble()
	e.Events.Context(ctx, "command.transmit", "sequence", seq, "attempt", 1, "bytes", len(packet), "acknowledged", false)
	err := e.sendSession(s, packet)
	if err == nil {
		if p.Control.MsgType == 17 {
			s.teardown()
		} else {
			err = s.processEvent(&Event{ID: EventSendPkt, MsgType: p.Control.MsgType})
		}
	}
	s.mu.Unlock()
	return err
}

func (e *Engine) requestOnSession(ctx context.Context, s *Session, p *capwap.ParsedPacket, elements []capwap.Element) (CommandResult, error) {
	ticket, err := e.queueOnSession(ctx, s, p, elements)
	if err != nil {
		return CommandResult{}, err
	}
	return ticket.Wait(ctx)
}
func (e *Engine) executeOnSession(ctx context.Context, s *Session, p *capwap.ParsedPacket, elements []capwap.Element) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, err
	}
	root := s.transportRoot()
	root.mu.Lock()
	if root.commandGate == nil {
		root.commandGate = make(chan struct{}, 1)
	}
	gate := root.commandGate
	root.mu.Unlock()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return CommandResult{}, ctx.Err()
	case <-s.closed:
		return CommandResult{}, errors.New("AP session closed")
	case <-root.closed:
		return CommandResult{}, errors.New("AP transport closed")
	}
	s.mu.Lock()
	if s.dead {
		s.mu.Unlock()
		return CommandResult{}, errors.New("AP session closed")
	}
	if err := s.processEvent(&Event{ID: EventSendPktCheck, MsgType: p.Control.MsgType}); err != nil {
		s.mu.Unlock()
		return CommandResult{}, err
	}
	if ref, ok := ctx.Value(sessionContextKey{}).(sessionReference); ok && ref.id != sessionID(s) {
		s.mu.Unlock()
		return CommandResult{}, errors.New("AP identity changed")
	}
	if ref, ok := ctx.Value(sessionContextKey{}).(sessionReference); ok && !ref.connected.Equal(s.Created) {
		s.mu.Unlock()
		return CommandResult{}, errors.New("AP session changed")
	}
	if s.pending == nil {
		s.pending = map[uint8]*pendingCommand{}
	}
	if len(s.pending) > 0 {
		s.mu.Unlock()
		return CommandResult{}, errors.New("AP already has a pending command")
	}
	if root != s {
		root.mu.Lock()
		if err := root.processEvent(&Event{ID: EventSendPktCheck, MsgType: meshTransportMessageType(p.Control.MsgType)}); err != nil {
			root.mu.Unlock()
			s.mu.Unlock()
			return CommandResult{}, err
		}
	}
	seq := root.OutSeq + 1
	if seq == 0 {
		seq = 1
	}
	root.OutSeq = seq
	if root != s {
		root.mu.Unlock()
	}
	s.OutSeq = seq
	// The physical CAP transport owns the retransmission timer, including
	// requests addressed to a logical Mesh child (590590/5910dc/592480).
	if root != s {
		root.mu.Lock()
	}
	maxRetries := root.RetransMax
	if maxRetries == 0 && !root.retransmitReported {
		maxRetries = 5
	}
	if root.apEntry == nil || !root.apEntry.HasCapability(11) {
		maxRetries = 0
	}
	interval := time.Duration(root.RetransInterval) * time.Millisecond
	if interval <= 0 && !root.retransmitReported {
		interval = 3 * time.Second
	}
	constantInterval := root.RetransMode != 0
	intervalCap := max(60*time.Second, time.Duration(root.EchoInterval)*time.Second)
	if root != s {
		root.mu.Unlock()
	}
	interval = min(interval, intervalCap)
	p.Control.SeqNum = seq
	p.Elements = elements
	pending := &pendingCommand{done: make(chan CommandResult, 1)}
	s.pending[seq] = pending
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.pending, seq); s.mu.Unlock() }()
	packet := p.Assemble()
	complete := func(result CommandResult) (CommandResult, error) {
		e.Events.Context(ctx, "command.response", "sequence", seq, "response_type", result.Type, "result_code", result.Result)
		s.mu.Lock()
		dead := s.dead
		s.mu.Unlock()
		if dead && p.Control.MsgType != 17 {
			return CommandResult{}, errors.New("AP session closed")
		}
		if result.Result != nil && *result.Result != 0 {
			return result, &CommandRejectedError{Code: *result.Result}
		}
		return result, nil
	}
	for i := 0; i <= maxRetries; i++ {
		s.mu.Lock()
		// The timer and response channels can both be ready. Once the ACK
		// handler has stopped this transaction, no retry may be sent even
		// if select happened to choose the timer arm first.
		if pending.received {
			s.mu.Unlock()
			return complete(<-pending.done)
		}
		e.Events.Context(ctx, "command.transmit", "sequence", seq, "attempt", i+1, "bytes", len(packet))
		var err error
		if i > 0 {
			// ac_retransmit_packet_send rechecks the current FSM on every
			// retry, then emits SEND_PKT again after a successful write.
			err = s.processEvent(&Event{ID: EventSendPktCheck, MsgType: p.Control.MsgType})
		}
		if err == nil {
			err = e.sendSession(s, packet)
		}
		if err == nil {
			err = s.processEvent(&Event{ID: EventSendPkt, MsgType: p.Control.MsgType})
		}
		s.mu.Unlock()
		if err != nil {
			if i == 0 {
				return CommandResult{}, err
			}
			// cw_ac_retransmit_timeout_handler@591828 rearms even when
			// the retransmission fails. Keep the transaction/FIFO owner
			// until ACK or exhaustion rather than silently abandoning it.
			e.Events.Context(ctx, "command.retry_failed", "sequence", seq, "attempt", i+1, "error", err.Error())
		}
		timer := time.NewTimer(interval)
		select {
		case result := <-pending.done:
			timer.Stop()
			return complete(result)
		case <-ctx.Done():
			timer.Stop()
			return CommandResult{}, ctx.Err()
		case <-s.closed:
			timer.Stop()
			if p.Control.MsgType == 17 {
				select {
				case result := <-pending.done:
					if result.Result != nil && *result.Result != 0 {
						return result, &CommandRejectedError{Code: *result.Result}
					}
					return result, nil
				default:
				}
			}
			return CommandResult{}, errors.New("AP session closed")
		case <-root.closed:
			timer.Stop()
			// On a physical CAP, Reset ACK closes both s and root before
			// this goroutine resumes. Either select arm must consume it.
			if p.Control.MsgType == 17 {
				select {
				case result := <-pending.done:
					if result.Result != nil && *result.Result != 0 {
						return result, &CommandRejectedError{Code: *result.Result}
					}
					return result, nil
				default:
				}
			}
			return CommandResult{}, errors.New("AP transport closed")
		case <-timer.C:
			e.Events.Context(ctx, "command.retry_timeout", "sequence", seq, "attempt", i+1)
			if !constantInterval {
				interval = min(interval*2, intervalCap)
			}
		}
	}
	if !e.expirePendingCommand(s, pending) {
		return complete(<-pending.done)
	}
	return CommandResult{}, errors.New("AP acknowledgement timeout")
}

// ac_msg_handle@59270c stops the retransmit timer via 592648 before the
// next transaction. A Go timer already delivered to its channel cannot be
// withdrawn by Stop, so arbitrate expiry and accepted responses under the
// same logical session mutex. Child -> CAP lock order matches the sender.
func (e *Engine) expirePendingCommand(s *Session, pending *pendingCommand) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pending.received {
		return false
	}
	root := s.transportRoot()
	if root != s {
		root.mu.Lock()
		defer root.mu.Unlock()
	}
	if !s.dead && !root.dead {
		_ = root.processEvent(&Event{ID: EventTimeout, Timer: TimerRetransmit})
	}
	return true
}
func (s *Session) responseResult(req *capwap.ParsedPacket) (*pendingCommand, CommandResult, string) {
	result := CommandResult{Status: "acknowledged", Type: req.Control.MsgType, Sequence: req.Control.SeqNum}
	for _, el := range req.Elements {
		if el.Type == 0x21 {
			if len(el.Value) != 4 || result.Result != nil {
				return nil, result, "malformed_result_code"
			}
			v := binary.BigEndian.Uint32(el.Value)
			result.Result = &v
		}
	}
	switch req.Control.MsgType {
	case 4, 8, 16, 22, 24, 26, capwap.MsgIe2:
		if result.Result == nil {
			return nil, result, "missing_result_code"
		}
	}
	if !nativeResponseElementsPresent(req) {
		return nil, result, "invalid_response_elements"
	}
	p := s.pending[req.Control.SeqNum]
	if p == nil {
		return nil, result, "no_pending_sequence"
	}
	if p.received {
		return nil, result, "duplicate_response"
	}
	return p, result, "matched"
}

// ac_msg_handle matches the active sequence, not request-type+1. Preserve the
// parser's mandatory response-element gate before consuming that sequence.
// Native cw_header_parse puts WBID at parsed header byte4, used by587040.
func nativeResponseElementsPresent(p *capwap.ParsedPacket) bool {
	has := func(typ uint16) bool {
		for _, e := range p.Elements {
			if e.Type == typ {
				return true
			}
		}
		return false
	}
	all := func(types ...uint16) bool {
		for _, typ := range types {
			if !has(typ) {
				return false
			}
		}
		return true
	}
	switch p.Control.MsgType {
	case 2, 20:
		return all(1, 4) && (has(10) || has(11)) && (p.Header.Wbid != 1 || has(0x418))
	case 4:
		return all(0x21, 1, 4, 0x35, 0x1e) && (has(10) || has(11)) && (p.Header.Wbid != 1 || has(0x418))
	case 6:
		return all(0xc, 0x10, 0x17, 0x28) && (has(2) || has(3))
	case 8, 16, 22, 24, 26, capwap.MsgIe2:
		return has(0x21)
	case 10, 12, 14, 18:
		return true
	default:
		return false
	}
}

func (s *Session) acknowledge(req *capwap.ParsedPacket) (bool, string) {
	p, result, reason := s.responseResult(req)
	if p == nil {
		return false, reason
	}
	p.received = true
	p.done <- result
	return true, reason
}

// Session mutex held. Lifecycle and inventory consume the same typed facts.
func (s *Session) statusLocked() APStatus {
	v := APStatus{liveSession: s, ID: sessionID(s), Address: s.Addr.String(), State: StateNames[s.State], Online: s.State == StateRun && !s.dead, LastSeen: s.LastSeen, ConnectedAt: s.Created}
	if s.meshParent != nil {
		v.Encapsulated = true
		v.MeshParent = sessionID(s.meshParent)
	}
	v.MeshPolicyMask = s.meshPolicyMask
	v.MeshPolicy = s.meshPolicy
	if len(s.meshChildren) > 0 {
		v.MeshChildren = make([]string, 0, len(s.meshChildren))
		for mac := range s.meshChildren {
			v.MeshChildren = append(v.MeshChildren, mac)
		}
		sort.Strings(v.MeshChildren)
	}
	v.APDBInfo = append([]byte(nil), s.apdbInfo...)
	if s.apEntry != nil {
		v.LEDStatus = s.apEntry.LEDStatus
	}
	v.MultiLink = s.multiLink
	v.MultiLinkSet = s.multiLinkSet
	v.MeshEnabled = s.meshEnabled
	v.MeshEnabledSet = s.meshEnabledSet
	if s.multiSumSet {
		v.MultiLinkChecksum = fmt.Sprintf("%x", s.multiChecksum[:])
	}
	if s.meshReport != nil {
		b, _ := json.Marshal(s.meshReport)
		_ = json.Unmarshal(b, &v.Mesh)
	}
	if s.channelScan != nil {
		r := *s.channelScan
		r.Channels = append([]capwap.ChannelScanSample{}, r.Channels...)
		v.ChannelScan = &r
	}
	if s.arpScan != nil {
		r := *s.arpScan
		r.Entries = append([]ARPScanEntry{}, r.Entries...)
		v.ARPScan = &r
	}
	for _, r := range s.rrmReports {
		b, _ := json.Marshal(r)
		var copy RRMReport
		_ = json.Unmarshal(b, &copy)
		v.RRMReports = append(v.RRMReports, copy)
	}
	v.Telemetry = cloneTelemetry(s.telemetry)
	for _, r := range s.radioStatus {
		v.RadioStatus = append(v.RadioStatus, r)
	}
	sort.Slice(v.RadioStatus, func(i, j int) bool { return v.RadioStatus[i].Radio < v.RadioStatus[j].Radio })
	v.VAPStatistics = append([]capwap.APVAPStatistics{}, s.vapStatistics...)
	for _, r := range s.radioStatistics {
		v.RadioStatistics = append(v.RadioStatistics, r)
	}
	sort.Slice(v.RadioStatistics, func(i, j int) bool { return v.RadioStatistics[i].Radio < v.RadioStatistics[j].Radio })
	v.ReportedSSIDs = append([]ReportedSSID{}, s.reportedSSIDs...)
	if a := s.apEntry; a != nil {
		v.HDAPPairReported, v.HDAPPeerMAC, v.HDAPDirection = a.HDAPPairReported, a.HDAPPeerMAC, a.HDAPDirection
		v.HDAPModel, v.HDAPBaseID = a.HDAPModel, a.HDAPBaseID
		if a.HDAPPeerID != nil {
			id := *a.HDAPPeerID
			v.HDAPPeerID = &id
		}
		if a.radioFeatureDefaults != nil {
			d := *a.radioFeatureDefaults
			v.RadioFeatureDefaults = &d
		}
		v.ModelID = a.ModelID
		v.ProductType, v.MeshDevice = a.ProductType, a.MeshDevice
		if v.MeshParent == "" {
			v.MeshParent = a.MeshParent
		}
		if a.RadioLinkage != nil {
			b, _ := json.Marshal(a.RadioLinkage)
			_ = json.Unmarshal(b, &v.RadioLinkage)
		}
		v.HardwareID = a.HardwareID
		v.FirmwareID = a.FirmwareID
		v.BlockedFirmware = append([]string{}, a.BlockedFirmware...)
		v.VapInfoList = append(capwap.PrivVapInfoList(nil), a.VapInfoList...)
		v.VapParent = a.VapParent
		if a.VapParent != "" {
			v.MeshPAP, v.MeshPAPKnown = a.VapParent, true
		}
		v.SoftwareVersion = a.SoftwareVersion
		v.EDCAPresets = a.EDCAPresets
		v.GeneralCapabilities = append([]uint32{}, a.GeneralCapabilities...)
		v.SubCapabilities = map[uint16]uint32{}
		for key, val := range a.SubCapabilities {
			v.SubCapabilities[key] = val
		}
		v.ExtWirePhys = a.ExtWirePhys
		v.Features = map[string]bool{}
		for name, bit := range map[string]int{"rf_mode_change": 92, "mesh": 44, "usb": 100, "storm_control": 14, "dhcp_defense": 15, "arp_defense": 16, "dhcpv6_defense": 30, "nd_defense": 31, "rssi_control": 1, "band_navigation": 3, "channel_optimization": 9, "airtime": 10, "ssid_rate_limit": 13, "new_security_format": 32, "frame_rate_control": 57, "edca": 61, "wifi6_features": 70, "tdcp": 49, "multicast": 43, "multicast_per_ssid": 43, "band_steering": 21} {
			v.Features[name] = a.HasCapability(bit)
		}
		v.Features["arp_scan"] = v.SupportsARPScan()
		v.Features["mesh_backhaul_mode"] = v.SupportsMeshBackhaulMode()
		v.Features["port_vlan_extended"] = v.UsesExtendedPortVLAN()
		v.Features["port_vlan"] = v.UsesExtendedPortVLAN() || a.ExtWirePhys >= 1 && a.ExtWirePhys <= 4
		v.Features["port_enable"] = v.SupportsPortEnable()
		v.Features["statistics_control"] = a.HasCapability(24)
		v.Features["arp_defense_mode_scope"] = a.HasCapability(16) && a.SubCapabilities[16]&1 != 0
		v.Features["mlo"] = a.SubCapabilities[0x5f]&2 != 0
		v.Features["vlan_pool"] = a.HasCapability(98) && a.SubCapabilities[0x5f]&8 != 0
		v.Features["multicast_to_unicast"] = a.HasCapability(99) && a.SubCapabilities[99]&1 != 0
		v.Features["multicast_mcs_rate"] = v.SupportsMulticastMCS()
		v.Features["edca_mode"] = a.HasCapability(61) && a.SubCapabilities[0x3d]&2 != 0
		v.Ports = append([]PortCapability{}, a.Ports...)
		v.ExtWirePhys = a.ExtWirePhys
		v.SupportTrunk = a.SupportTrunk
		v.Features["trunk"] = a.SupportTrunk
		v.EntryID = a.EntryID
		v.Name = a.Name
		v.Serial = a.Serial
		v.Location = a.Location
		b, _ := json.Marshal(a.RadioModes)
		_ = json.Unmarshal(b, &v.RadioModes)
		if a.RadioMode != nil {
			mode := *a.RadioMode
			v.RadioMode = &mode
		}
		v.MAC = a.MAC
		v.Radios = a.RadioCount
		v.LocalIP = fmt.Sprintf("%d.%d.%d.%d", a.LocalIP[0], a.LocalIP[1], a.LocalIP[2], a.LocalIP[3])
		v.Model = a.Model
		v.HardwareVersion = a.HardwareVersion
		v.Capabilities = append([]RadioCapability{}, a.Capabilities...)
	}
	return v
}
