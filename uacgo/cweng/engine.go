package cweng

import (
	"encoding/binary"
	"fmt"
	"golang.org/x/net/ipv4"
	"log"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"uacgo/capwap"
	"uacgo/controllercfg"
	"uacgo/internal/eventlog"
	"uacgo/internal/legacydtls"
)

// Engine is the AC-side CAPWAP engine. It mirrors the binary's structure:
// one UDP socket pair (v4+v6 combined in Go), a session table, per-message
// handler chains registered by the subsystems, and the session FSM.
type Engine struct {
	Events         *eventlog.Log
	commandID      atomic.Uint64
	tdcpSeq        atomic.Uint32
	outboundMu     sync.Mutex
	outbound       map[*Session]*commandQueue
	apdb           *APDB
	mu             sync.Mutex
	conn           *net.UDPConn
	sessions       map[string]*Session
	reg            *registry
	acData         *AcDataCounters
	packetConn     *ipv4.PacketConn
	interfaceIndex int
	legacyDTLS     *legacydtls.Server
	trace          func(string, []byte)
	fragments      capwap.Reassembler

	resources         atomic.Pointer[engineResources]
	Debug             bool
	RetransIntervalMs int // profile default_retransmit_time (ms, test-tunable)
	RetransMax        int // profile retransmit_max_retries

	// Identity used by the built-in response builders (runtime values the
	// binary reads from its config store).
	ACName      string
	ACVersion   string
	ACFirmware  string
	ControlIP   [4]byte
	ControlIPv6 [16]byte
	ControlPort uint16
	RadioTypes  [][2]uint8 // radio id + type flags for 0x418 elements
	// Deprecated: retained for embedding compatibility; Config replies use
	// the AP's inventory report, never the desired service database.
	V4WLANEntries func() []capwap.PrivWlanEntry
	wservice      bool
	// APAccount supplies private3d: username[64] + password[64]. This is
	// an account element, not an AP display-name element.
	APAccount          func(ap string) *capwap.PrivApUser
	APConfigTimers     func(APStatus) (uint8, uint32)
	ActiveStationCount func() int
	// V4BalanceEnabled mirrors balance_db_config_get()[0]: bit 0 of the
	// config-status 0x26 private value is set when AC load balancing is on.
	V4BalanceEnabled func(ap string) bool

	// sendToForTest overrides the raw send path in unit tests.
	sendToForTest         func(*net.UDPAddr, []byte) error
	apStore               APStore
	multiMu               sync.Mutex
	multiChanged          map[string]bool
	standby               map[string]standbyAP
	standbyTimer          *time.Timer
	standbyGeneration     uint64
	standbyStopped        bool
	configChecksums       map[string][16]byte
	checksumPath          string
	OnConfigurationResync func(APStatus)
	OnMasterChecksum      func(APStatus, bool) // changed flag passed to native master WLAN initialization
	OnMaster              func(APStatus)       // fires even when checksum matches (e.g. clock callback)
	OnDiscoveryAP         func(APStatus) error

	// EntEvent hooks override ent2 reset and ent1 run. Natural teardown
	// dispatches ent0 through RegisterEnt separately.
	OnEntReset func(*Session) error
	OnEntRun   func(*Session) error
	OnDelete   func(*Session)
	OnAPState  func(APStatus)
	// Called during Join with the session lock held, before a success response.
	// first is determined by persistent inventory, not transient online state.
	OnAPJoin func(ap APStatus, first bool) error
	// ResolveVapParent mirrors _apmngr_pkt_join_req_listen private 0x8c:
	// station MAC -> current AP id -> authenticated AP entry.
	ResolveVapParent func([6]byte) string
	// Set before Run. Nil retains protocol-only operation for engine users.
	ObserveAssociation func(ap string, radio, wlan uint8, mac [6]byte) bool
	AdmitStation       func(ap string, radio, wlan uint8) bool
	// Runs under the AP session lock; must not call session/engine readers.
	CheckAssociation    func(ap string, radio, wlan uint8, mac [6]byte, rssi *int8, mlo *capwap.AssociationMLO) uint32
	AdmitClient         func(ap string, radio, wlan uint8, mac [6]byte, rssi *int8) bool
	meshChildAuthorize  func(string, time.Time, string, uint8) bool
	meshMu              sync.Mutex
	meshChildren        map[string]map[string]struct{}
	meshAPs             map[string]meshAPState
	meshPAPVersion      uint64
	meshDeletedEpochs   map[string]time.Time
	meshRoamTimers      map[string]*time.Timer
	meshRoamGeneration  map[string]uint64
	meshStopped         bool
	MeshAutoSwitch      func() bool
	MeshDiscoveryActive func(string) bool
	OnMeshDiscovery     func(APStatus, []MeshDiscovery, []MeshOperationStatus)
	// MeshChildJoin gates the V4 msg3 private 0x76/0x10 child-join branch.
	MeshChildJoin func(parent, child [6]byte) bool
	// OnMeshPolicy receives V4 msg3 private 0x76/0x1b policy_mask+policy.
	MeshSettings        func(APStatus) (global, enabled bool)
	OnMeshEnable        func(ap string, enabled bool)
	OnMeshPolicy        func(ap string, mask, policy uint32)
	OnRoamingTrigger    func(ap string, connection time.Time, report capwap.PrivRoamingTrigger)
	OnStationDiscovery  func(ap string, connection time.Time, mac [6]byte)
	OnStationStatistics func(ap string, connection time.Time, stats capwap.StaStatisticsRecord)
	// Current global control, read at priority80 before consuming reports.
	// Nil uses the firmware defaults: station/AP on, RSSI off.
	StatisticsControl  func() capwap.PrivStatisticsControl
	OnRSSIStatistics   func(ap string, connection time.Time, stats capwap.PrivRssiStatistics)
	OnAPStatistics     func(ap string, connection time.Time, stats capwap.PrivApStatistics)
	OnBSSIDLocations   func(ap string, connection time.Time, rows []capwap.BSSIDLocation)
	OnRRMReport        func(ap string, connection time.Time, report capwap.PrivRrmNeighsList)
	OnChannelScan      func(ap string, connection time.Time, rows []capwap.ChannelScanSample)
	OnLLDP             func(ap string, connection time.Time, report capwap.PrivLLDPReport)
	OnAPLog            func(ap string, connection time.Time, log capwap.PrivApLog)
	OnSensorReport     func(ap string, connection time.Time, value uint32)
	OnSniffingStats    func(ap string, connection time.Time, stats capwap.PrvSniffingStatistics)
	OnMultiLink        func(ap string, connection time.Time, link *uint32, checksum *[16]byte)
	MultiLinkResult    func(ap string, link *uint32, checksum *[16]byte) (uint32, bool)
	OnAPTimeDrift      func(ap string, connection time.Time, sync capwap.PrivTimeSync, skew uint32)
	OnPassthrough      func(ap string, connection time.Time, info capwap.PrivPassthrough)
	OnLEDStatus        func(ap string, connection time.Time, status uint32)
	OnRadioObservation func(ap string, connection time.Time, row RadioStatus)
	OnStationPMK       func(ap string, connection time.Time, special bool, request capwap.PrivStaPMKReq) *capwap.PrivStaPMKReq
}

// LocalPort returns the bound UDP port (test/diagnostic helper).
func (e *Engine) LocalPort() int {
	if e.conn == nil {
		return 0
	}
	return e.conn.LocalAddr().(*net.UDPAddr).Port
}

var debugEngine = os.Getenv("UACGO_DEBUG") != ""

func NewEngine(port uint16) (*Engine, error) {
	addr := &net.UDPAddr{Port: int(port)}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		conn:              conn,
		sessions:          make(map[string]*Session),
		reg:               newRegistry(),
		acData:            &AcDataCounters{},
		RetransIntervalMs: 3000,
		RetransMax:        5,
		ACName:            "TL-AC100",
		ACVersion:         "1.0",
		ACFirmware:        "1.0.1 Build 20140919 Rel.59746",
		ControlPort:       port,
	}
	r := controllercfg.Defaults()
	e.SetResourceLimits(r.MaxAPSessions, r.CommandQueueDepth)
	// Original Join priority120 follows APDB256/ACPDT200 and precedes
	// radio115/upgrade100. The manager inserts callbacks in descending order.
	e.Register(3, 120, "apmngr_registration", func(ctx *Ctx, _, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) {
			return true
		}
		if err := e.registerAPJoin(ctx.Session); err != nil {
			e.Events.Event("ap.registration_failed", "ap_id", sessionID(ctx.Session), "error", err.Error())
			ctx.Abort = true
			return false
		}
		return true
	})
	return e, nil
}

// Register mirrors serv_msg_mngr_register.
func (e *Engine) Register(msgType uint32, prio uint16, name string, h Handler) {
	e.reg.Register(msgType, prio, name, h)
}

// RegisterEnt mirrors serv_ent_mngr_register (0/2 reset, 1 run, 3 ifindex).
func (e *Engine) RegisterEnt(ent uint, prio uint16, name string, h Handler) {
	e.reg.RegisterEnt(ent, prio, name, h)
}

// Run serves until the connection closes (cw_ac_run → cw_ac_run_callback).
func (e *Engine) Run() error {
	buf := make([]byte, capwap.MaxUdpPayload)
	for {
		var n int
		var addr *net.UDPAddr
		var err error
		if e.packetConn != nil {
			var peer net.Addr
			var cm *ipv4.ControlMessage
			n, cm, peer, err = e.packetConn.ReadFrom(buf)
			if err == nil && (cm == nil || cm.IfIndex != e.interfaceIndex) {
				continue
			}
			addr, _ = peer.(*net.UDPAddr)
		} else {
			n, addr, err = e.conn.ReadFromUDP(buf)
		}
		if err != nil {
			return err
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		if e.trace != nil {
			e.trace("rx", pkt)
		}
		e.handleDatagram(pkt, addr)
	}
}

// sendToForTest overrides the raw send path in unit tests.
var _ = net.IPv4

func (e *Engine) sendTo(addr *net.UDPAddr, b []byte) error {
	if e.sendToForTest != nil {
		return e.sendToForTest(addr, b)
	}
	if addr == nil {
		return fmt.Errorf("nil peer addr")
	}
	if e.legacyDTLS != nil && !(len(b) >= 12 && binary.BigEndian.Uint32(b[8:12]) == capwap.MsgDiscoveryResponse) {
		if !e.legacyDTLS.Established(addr.String()) {
			return fmt.Errorf("AP DTLS session is unavailable")
		}
		if e.trace != nil {
			e.trace("plain-tx", b)
		}
		packet, err := e.legacyDTLS.Encrypt(addr.String(), b)
		if err != nil {
			return err
		}
		b = append([]byte{1, 0, 0, 0}, packet...)
	}
	return e.sendRaw(addr, b)
}

// sendSession is called with s.mu held, so teardown cannot race plaintext
// sends. DTLS additionally pins encryption to this session's handshake.
func (e *Engine) sendSession(s *Session, b []byte) error {
	if s.meshParent != nil {
		return e.sendMeshSession(s, b)
	}
	if len(b) <= 1200 {
		return e.sendSessionFragment(s, b)
	}
	s.fragmentID++
	packets, err := capwap.FragmentPacket(b, s.fragmentID, 1200)
	if err != nil {
		return err
	}
	for _, packet := range packets {
		if err := e.sendSessionFragment(s, packet); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) sendSessionFragment(s *Session, b []byte) error {
	if s.dead {
		return fmt.Errorf("AP session closed")
	}
	if e.legacyDTLS == nil || e.sendToForTest != nil {
		return e.sendTo(s.Addr, b)
	}
	packet, err := e.legacyDTLS.EncryptGeneration(s.Addr.String(), s.transportGeneration, b)
	if err != nil {
		return err
	}
	if e.trace != nil {
		e.trace("plain-tx", b)
	}
	return e.sendRaw(s.Addr, append([]byte{1, 0, 0, 0}, packet...))
}

func (e *Engine) sendRaw(addr *net.UDPAddr, b []byte) error {
	if e.trace != nil {
		e.trace("tx", b)
	}
	if e.packetConn != nil {
		_, err := e.packetConn.WriteTo(b, &ipv4.ControlMessage{IfIndex: e.interfaceIndex, Src: net.IP(e.ControlIP[:])}, addr)
		return err
	}
	_, err := e.conn.WriteToUDP(b, addr)
	return err
}

// BindInterface filters received packets by IP_PKTINFO and selects the same
// interface for replies, while retaining limited-broadcast discovery.
func (e *Engine) BindInterface(name string) error {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return err
	}
	p := ipv4.NewPacketConn(e.conn)
	if err = p.SetControlMessage(ipv4.FlagInterface, true); err != nil {
		return err
	}
	e.packetConn = p
	e.interfaceIndex = iface.Index
	// 5605d8 selects the first address in 2000::/3 on this interface;
	// link-local and ULA addresses must not be advertised in public36.
	if addrs, addrErr := iface.Addrs(); addrErr == nil {
		for _, addr := range addrs {
			ip, _, _ := net.ParseCIDR(addr.String())
			if ip = ip.To16(); ip != nil && ip.To4() == nil && ip[0]&0xe0 == 0x20 {
				copy(e.ControlIPv6[:], ip)
				break
			}
		}
	}
	return nil
}
func (e *Engine) BoundInterface() string {
	if e.interfaceIndex == 0 {
		return ""
	}
	nic, err := net.InterfaceByIndex(e.interfaceIndex)
	if err != nil {
		return ""
	}
	return nic.Name
}

func (e *Engine) EnableLegacyDTLS(certFile, keyFile string) error {
	var err error
	e.legacyDTLS, err = legacydtls.New(certFile, keyFile)
	if err == nil {
		e.legacyDTLS.SetMaxPeers(e.MaxAPSessions() + 8) // bounded room for reconnect handshakes
	}
	return err
}

// Trace records wire datagrams without exposing keys through ordinary logs.
func (e *Engine) Trace(fn func(string, []byte)) { e.trace = fn }
func (e *Engine) Close() error {
	e.multiMu.Lock()
	e.standbyStopped = true
	e.standbyGeneration++
	if e.standbyTimer != nil {
		e.standbyTimer.Stop()
		e.standbyTimer = nil
	}
	e.standby = nil
	e.multiMu.Unlock()
	e.meshMu.Lock()
	e.meshStopped = true
	for id, timer := range e.meshRoamTimers {
		timer.Stop()
		delete(e.meshRoamTimers, id)
		e.meshRoamGeneration[id]++
	}
	e.meshMu.Unlock()
	for _, s := range e.sessionList() {
		s.mu.Lock()
		if e.legacyDTLS != nil {
			if b, err := e.legacyDTLS.Close(s.Addr.String()); err == nil && len(b) > 0 {
				_ = e.sendRaw(s.Addr, append([]byte{1, 0, 0, 0}, b...))
			}
		}
		s.teardown()
		s.mu.Unlock()
	}
	return e.conn.Close()
}

// handleDatagram mirrors cw_ac_data_network_process + ac_msg_pretreat +
// ac_msg_handle for the no-DTLS configuration the AC100 ships with.
func (e *Engine) handleDatagram(raw []byte, addr *net.UDPAddr) {
	if len(raw) >= 4 && raw[0] == 1 && raw[1] == 0 && raw[2] == 0 && raw[3] == 0 {
		if e.legacyDTLS == nil {
			return
		}
		responses, packets, err := e.legacyDTLS.Handle(addr.String(), raw[4:])
		for _, b := range responses {
			_ = e.sendRaw(addr, append([]byte{1, 0, 0, 0}, b...))
		}
		if err != nil {
			e.Events.Event("transport.dtls_error", "remote", addr.String(), "error", err.Error())
			log.Printf("DTLS %s: %v", addr, err)
			return
		}
		for _, plain := range packets {
			if e.trace != nil {
				e.trace("plain-rx", plain)
			}
			e.handlePlainDatagram(plain, addr)
		}
		return
	}
	if e.legacyDTLS != nil && !capwap.IsDiscoveryRequest(raw) {
		return
	}
	e.handlePlainDatagram(raw, addr)
}

func (e *Engine) handlePlainDatagram(raw []byte, addr *net.UDPAddr) {
	peer := addr.String()
	if e.legacyDTLS != nil {
		peer += fmt.Sprintf("/%x", e.legacyDTLS.Generation(addr.String()))
	}
	complete, fragmentErr := e.fragments.Push(peer, raw)
	if fragmentErr != nil || complete == nil {
		return
	}
	raw = complete
	if len(raw) < 16 {
		return
	}
	if capwap.IsDiscoveryRequest(raw) {
		e.handleDiscovery(raw, addr)
		return
	}
	// parsed packet for the session path
	var req *capwap.ParsedPacket
	var err error
	if e.legacyDTLS != nil && e.legacyDTLS.Established(addr.String()) {
		req, err = capwap.ParseDTLSPacket(raw)
	} else {
		req, err = capwap.ParsePacket(raw)
	}
	if err != nil {
		return
	}
	msgType := req.Control.MsgType
	if e.Events.Enabled() && msgType != 13 && msgType != 14 {
		e.Events.Event("capwap.received", "remote", addr.String(), "message_type", msgType, "sequence", req.Control.SeqNum, "elements", elementSummary(req.Elements))
	}
	if debugEngine || e.Debug {
		log.Printf("[ENG] recv msg=%d seq=%d from %s", msgType, req.Control.SeqNum, addr)
	}
	s := e.sessionFor(addr)
	if s != nil && msgType == MsgJoin && s.databaseDeleted.Load() {
		s.mu.Lock()
		s.teardown()
		s.mu.Unlock()
		s = nil
	}
	if s != nil && e.handleMeshPublic(s, req) {
		return
	}
	if s != nil && msgType == MsgJoin && e.legacyDTLS != nil && s.transportGeneration != e.legacyDTLS.Generation(addr.String()) {
		s.mu.Lock()
		s.teardown()
		s.mu.Unlock()
		s = nil
	}

	if s == nil {
		// cw_ac_data_network_process: only join requests create sessions
		// (capwap_dtls_enable_switch == 0 path).
		if msgType != MsgJoin {
			return
		}
		ap, err := ParseAPEntry(req)
		if err == nil && len(ap.Capabilities) == 0 && e.apdb != nil {
			e.apdb.ResolveCapabilities(ap)
		}
		if err != nil {
			return
		}
		// An authenticated AP may reconnect from a new source port before
		// its old watchdog expires. Retire that identity before capacity
		// checks and before exposing it to management commands.
		id := ap.MAC
		if id == "" {
			id = ap.Serial
		}
		if id != "" {
			for _, old := range e.sessionList() {
				old.mu.Lock()
				if sessionID(old) == id {
					old.teardown()
				}
				old.mu.Unlock()
			}
		}
		s = newSession(addr, e.acData)
		if e.legacyDTLS != nil {
			s.transportGeneration = e.legacyDTLS.Generation(addr.String())
		}
		s.onAPState = e.observeSessionState
		s.onTeardown = func(x *Session) { e.removeSession(x) }
		s.onEntTeardown = e.notifySessionTeardown
		s.onEnterRun = func(x *Session) error {
			if e.OnEntRun != nil {
				return e.OnEntRun(x)
			}
			e.reg.fireEnt(1, &Ctx{Session: x})
			return nil
		}
		s.onEnterReset = func(x *Session) error {
			if e.OnEntReset != nil {
				return e.OnEntReset(x)
			}
			e.reg.fireEnt(2, &Ctx{Session: x})
			return nil
		}
		s.onDelete = func(x *Session) { e.removeSession(x) }
		s.send = func(x *Session, b []byte) error { return e.sendSession(x, b) }
		s.RetransInterval = e.RetransIntervalMs
		s.RetransMax = e.RetransMax
		// cw_fsm_ac_process_event(session, 8) — DTLS established (direct path)
		if err := s.processEvent(&Event{ID: EventDTLSEstab}); err != nil {
			log.Printf("fsm: %v", err)
		}
		s.apEntry = ap
		if !e.registerSession(s) {
			e.Events.Event("ap.session_rejected", "ap_id", id, "remote", addr.String(), "reason", "session_capacity")
			s.mu.Lock()
			s.teardown()
			s.mu.Unlock()
			return // capwap_ac_session_exceed_max_num: "just ignore it"
		}
	}

	e.handleSessionPacket(s, req, raw)
}

// handleSessionPacket mirrors ac_msg_pretreat + ac_msg_handle.
func (e *Engine) handleSessionPacket(s *Session, req *capwap.ParsedPacket, raw []byte) {
	if s.databaseDeleted.Load() && isRequestMsg(req.Control.MsgType) {
		return
	}
	s.incomingMu.Lock()
	defer s.incomingMu.Unlock()
	childResponse := e.preparePrivateMeshEvent(s, req)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead || s.databaseDeleted.Load() && isRequestMsg(req.Control.MsgType) {
		return
	}
	if debugEngine || e.Debug {
		log.Printf("[ENG] session pkt msg=%d seq=%d state=%s", req.Control.MsgType, req.Control.SeqNum, StateNames[s.State])
	}
	before := s.State
	defer func() {
		if before != s.State {
			e.Events.Event("ap.fsm", "ap_id", sessionID(s), "session", s.Created, "previous", StateNames[before], "state", StateNames[s.State], "message_type", req.Control.MsgType)
		}
	}()
	s.LastSeen = time.Now()

	msgType := req.Control.MsgType
	seq := req.Control.SeqNum

	// --- ac_msg_pretreat: illegal-sequence drop ---
	if isRequestMsg(msgType) && !s.VerifySeqWindow(seq) {
		e.Events.Event("capwap.ignored", "ap_id", sessionID(s), "sequence", seq, "message_type", msgType, "reason", "sequence_window")
		return
	}
	// --- FSM gate (event 1, arg = msg type) ---
	if err := s.gate(msgType); err != nil {
		e.Events.Event("capwap.ignored", "ap_id", sessionID(s), "message_type", msgType, "state", StateNames[s.State], "reason", "fsm_gate", "error", err.Error())
		return
	}

	// --- ac_msg_handle ---
	if isRequestMsg(msgType) {
		// ac_packet_is_right@5904a4 checks public21 on Change State
		// requests before any listener or response is constructed. Other
		// request kinds do not inherit this result-code gate.
		if msgType == MsgChangeStateEvent && !successfulResponse(req) {
			_ = s.recvResult(msgType, false)
			return
		}
		// duplicate request with a stored response → re-send it
		if s.DuplicateReq(seq) {
			e.Events.Event("capwap.duplicate", "ap_id", sessionID(s), "message_type", msgType, "sequence", seq)
			rsp := s.LastRspBuf
			if len(rsp) >= 12 && binary.BigEndian.Uint32(rsp[8:12]) == msgType+1 {
				e.sendSession(s, rsp)
			}
			return
		}
		rsp, err := capwap.NewParsedPacket(msgType + 1)
		if err != nil {
			return
		}
		// The vendor's V4 responses always carry Rid=0, WBID=1 and T=1.
		// Verified byte-for-byte against
		// ghidra-export/data/cw_{dis,join,cfg,cse}_rsp_*.bin, whose request
		// fixtures all start with 0x00104300 but whose responses start with
		// 0x00100300.
		rsp.Header.Rid = 0
		rsp.Header.Wbid = 1
		rsp.Header.T = 1
		rsp.Control.SeqNum = seq

		ctx := &Ctx{Session: s}
		rsp.Elements = append(rsp.Elements, childResponse...)
		e.reg.handleMsg(ctx, msgType, req, rsp)
		if msgType == MsgJoin && ctx.Abort {
			// A listener that could not produce a valid response (AP
			// persistence failure) aborts the Join; ordinary listener
			// return values are ignored, matching serv_mngr_handle.
			s.teardown()
			return
		}
		// 59270c checks the assembled Join response before sending. A
		// denied Join tears down; result7 (already joined) keeps the wait
		// state for a later retry. Neither branch transmits that response.
		if msgType == MsgJoin && !successfulResponse(rsp) {
			result, _ := elementOf(rsp, 0x21)
			if len(result.Value) != 4 || capwap.Uint32BE(result.Value) != 7 {
				s.teardown()
			}
			return
		}

		out := rsp.Assemble()
		if debugEngine || e.Debug {
			log.Printf("[ENG] sending rsp len=%d elements=%s", len(out), elementSummary(rsp.Elements))
		}
		if err := e.sendSession(s, out); err != nil {
			e.Events.Event("capwap.response_failed", "ap_id", sessionID(s), "request_type", msgType, "sequence", seq, "error", err.Error())
			if debugEngine || e.Debug {
				log.Printf("[ENG] send err: %v", err)
			}
			return
		}
		s.NoteSeq(seq, out)
		_ = s.recvResult(msgType, true)
		return
	}

	// V4 ac_msg_handle@59270c dispatches a response only for the active
	// request sequence. A delayed/unsolicited reply cannot mutate radio,
	// upgrade or RPC state. Finish all listeners before releasing the queue.
	pending, result, reason := s.responseResult(req)
	accepted := pending != nil
	e.Events.Event("command.acknowledgement", "ap_id", sessionID(s), "session", s.Created, "message_type", msgType, "sequence", seq, "accepted", accepted, "reason", reason)
	if accepted {
		ctx := &Ctx{Session: s}
		e.reg.handleMsg(ctx, msgType, req, nil)
		pending.received = true
		pending.done <- result
	}
	// Original parsing rejects malformed responses before ac_msg_handle. A
	// valid unmatched sequence still reaches its final RECV_PKT FSM event,
	// while service listeners and the pending FIFO remain untouched.
	if reason == "matched" || reason == "no_pending_sequence" || reason == "duplicate_response" {
		_ = s.recvResult(msgType, true)
	}
}

// handleDiscovery mirrors capwap_ac_discovery_handle @0x591ae4:
// build a Discovery Response (msg 2) via the registered msg-1 handlers and
// send it; no session state involved.
func (e *Engine) handleDiscovery(raw []byte, addr *net.UDPAddr) {
	e.Events.Event("ap.discovery", "remote", addr.String(), "control_ip", net.IP(e.ControlIP[:]).String(), "interface", e.BoundInterface())
	req, err := capwap.ParsePacket(raw)
	if err != nil {
		return
	}
	if parent := e.sessionFor(addr); parent != nil && e.handleMeshDiscovery(parent, req) {
		return
	}
	rsp, err := capwap.NewParsedPacket(capwap.MsgDiscoveryResponse)
	if err != nil {
		return
	}
	rsp.Header.Rid = 0
	rsp.Header.Wbid = 1
	rsp.Header.T = 1
	rsp.Control.SeqNum = req.Control.SeqNum
	e.reg.handleMsg(&Ctx{Session: nil, Peer: addr}, capwap.MsgDiscoveryRequest, req, rsp)
	out := rsp.Assemble()
	_ = e.sendTo(addr, out)
}

func (e *Engine) sessionFor(addr *net.UDPAddr) *Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sessions[addr.String()]
}

func (e *Engine) removeSession(s *Session) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cur, ok := e.sessions[s.sessionKey()]; ok && cur == s {
		delete(e.sessions, s.sessionKey())
		if s.meshParent == nil && e.legacyDTLS != nil && s.transportGeneration == e.legacyDTLS.Generation(s.Addr.String()) {
			e.legacyDTLS.Remove(s.Addr.String())
		}
	}
}

// isRequestMsg mirrors ac_packet_is_request @0x590438: bitmask 0xaa28 over
// msg types < 0x10 → {3,5,9,11,13,15}.
func isRequestMsg(t uint32) bool {
	if t >= 0x10 {
		return false
	}
	return 1<<(t&0x1f)&0xaa28 != 0
}

// WorkerIndex mirrors ip_to_ac_data @0x589cc8 (load spread across workers).
func WorkerIndex(ip [4]byte, port uint16, n int) int {
	if n == 0 {
		return 0
	}
	sum := uint32(ip[0]) + uint32(ip[1]) + uint32(ip[2]) + uint32(ip[3]) + uint32(port&0xff)
	return int((sum + uint32(port)%uint32(n)) % uint32(n))
}

var _ = fmt.Sprintf // keep fmt for future logging paths
var _ = binary.BigEndian

func (e *Engine) notifySessionTeardown(s *Session) {
	e.reg.fireEnt(0, &Ctx{Session: s})
}
