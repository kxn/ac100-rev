package cweng

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"uacgo/capwap"
)

// Control message ids needed by the engine (values verified against the
// binary: capwap control header parse range 1..26; names from cw_control_msg_name).
const (
	MsgDiscovery        = 1
	MsgJoin             = 3
	MsgConfigStatus     = 5
	MsgConfigUpdateRsp  = 8
	MsgWTPEvent         = 9
	MsgChangeStateEvent = 11
	MsgEcho             = 13
	MsgImageDataRequest = 15
	MsgReset            = 17
)

// Event is the FSM event record (binary passes [id, arg] pairs;
// ac_msg_handle fires [3|2, msg_type], ac_msg_pretreat fires [1, msg_type],
// timers fire [5, timer_id]).
type Event struct {
	ID      uint32
	MsgType uint32 // arg for recv events
	Timer   uint32 // arg for timeout events
}

// AcDataCounters mirror the ac_data fields the FSM touches
// (ac_data+0x5c join count, +0x60 run count, +0x68 join fail, +0x6c csp fail —
// cw_fsm_ac_join_wait/finish/configure increment sites).
type AcDataCounters struct {
	JoinCount        atomic.Uint32 // ac_data+0x5c
	RunCount         atomic.Uint32 // ac_data+0x60
	JoinFailCount    atomic.Uint32 // ac_data+0x68
	DataCheckTimeout atomic.Uint32 // ac_data+0x70
	CSPFailCount     atomic.Uint32 // ac_data+0x6c
	EchoTimeout      atomic.Uint32 // ac_data+0x74 (cw_fsm_ac_run RUN ECHO exhaustion)
	RetransTimeout   atomic.Uint32 // ac_data+0x78 (RUN retransmit exhaustion)
}

// Session is the per-AP control session. Layout mirrors the binary's session
// struct fields the FSM engine reads/writes:
//
//	addr / acData / State(+0xb4) / EchoInterval(+0xd0) /
//	LastReqSeq(+0xa6) / LastRspBuf(+0xd4) / EchoWatchdog(+0xc8)
type Session struct {
	meshParent       *Session
	meshReport       *MeshReport
	meshPolicyMask   uint32
	meshPolicy       uint32
	meshChildren     map[string]struct{}
	meshEnabled      bool
	meshEnabledSet   bool
	apdbInfo         []byte
	multiLink        uint32
	multiLinkSet     bool
	multiChecksum    [16]byte
	expectedChecksum [16]byte
	multiChanged     bool
	multiSumSet      bool
	fragmentID       uint16
	channelScan      *ChannelScanReport
	arpScan          *ARPScanReport
	rrmReports       map[uint8]RRMReport
	rpc              map[uint32]chan []byte
	mu               sync.Mutex
	echoUpdatesMu    sync.Mutex
	echoUpdates      []echoIntervalUpdate
	echoUpdating     bool
	incomingMu       sync.Mutex // serializes preparation and dispatch without nesting CAP/child locks

	acData *AcDataCounters

	Addr         *net.UDPAddr // peer udp addr (binary keeps sockaddr + ifindex)
	State        uint32
	EchoInterval int // seconds; default 30 (l_timeouts[9] @0x74cfac)

	imageTransfer bool  // V4 session+0xb8 == 2 after first Image Data request
	OutSeq        uint8 // session+0xa4, AC-initiated request seq counter
	EchoMaxMisses int   // session+0xcc, default 5 (cw_fsm_ac_setup @0x59ce08)

	RetransInterval    int   // profile default_retransmit_time (session create)
	RetransMax         int   // profile retransmit_max_retries
	RetransMode        uint8 // V4 0x86 byte 4 (AP retransmit mode)
	retransmitReported bool

	LastReqSeq          int    // session+0xa6, -1 = none
	LastRspBuf          []byte // session+0xd4, resend on duplicate request
	EchoWatchdog        uint32 // session+0xc8
	LastSeen            time.Time
	Created             time.Time
	transportGeneration [32]byte
	radioStatus         map[uint8]RadioStatus
	radioStatistics     map[uint8]RadioStatistics
	vapStatistics       []capwap.APVAPStatistics
	telemetry           *WirelessTelemetry
	reports             map[uint16]APReport
	reportedSSIDs       []ReportedSSID

	pending     map[uint8]*pendingCommand
	commandGate chan struct{}
	apEntry     *APEntry // parsed join identity (for the apmngr store)

	// One FSM timer per session (V4 +0xbc), separate from request retries.
	timers          map[uint]*time.Timer
	timerGeneration uint64
	dead            bool
	databaseDeleted atomic.Bool // AP-manager deletion precedes transport Reset/ACK
	countedJoin     bool
	countedRun      bool
	closed          chan struct{}

	// hooks (set by engine)
	onAPState     func(APStatus)
	onTeardown    func(*Session)
	onEntTeardown func(*Session)
	onEnterRun    func(*Session) error
	onEnterReset  func(*Session) error
	onDelete      func(*Session)
	send          func(*Session, []byte) error
}

func newSession(addr *net.UDPAddr, acData *AcDataCounters) *Session {
	return &Session{
		acData:        acData,
		Addr:          addr,
		Created:       time.Now(),
		State:         StateIDLE, // cw_fsm_ac_setup @0x59ce08: state 1
		EchoInterval:  TimerTimeouts[TimerEchoInterval],
		LastReqSeq:    -1,
		EchoMaxMisses: 5,
		timers:        make(map[uint]*time.Timer),
		closed:        make(chan struct{}),
	}
}

func (s *Session) setState(st uint32) { s.State = st }

// setTimer mirrors cw_fsm_ac_timer_set @0x59cb34: restart the given FSM timer
// with its default timeout (session-sourced for ECHO_INTERVAL).
func (s *Session) setTimer(timer uint) {
	// V4 ignores retransmit here; that timer belongs to the send queue.
	if timer == 0 || timer > TimerRetransmit || timer == TimerRetransmit {
		return
	}
	s.clearTimers()
	d, ok := s.Timeout(timer)
	if !ok || d <= 0 {
		return
	}
	generation := s.timerGeneration
	s.timers[timer] = time.AfterFunc(time.Duration(d)*time.Second, func() { s.expireFSMTimer(timer, generation) })
}

func (s *Session) expireFSMTimer(timer uint, generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead || generation != s.timerGeneration || s.timers[timer] == nil {
		return
	}
	delete(s.timers, timer)
	_ = s.processEvent(&Event{ID: EventTimeout, Timer: uint32(timer)})
}

// clearTimers mirrors cw_fsm_ac_timer_clear @0x59ca38.
func (s *Session) clearTimers() {
	s.timerGeneration++
	for id, t := range s.timers {
		t.Stop()
		delete(s.timers, id)
	}
}

// teardown mirrors cw_fsm_ac_teardown@59d0b0: remove the session, emit
// ent0 and release its FSM occupancy. Reset deletion is a separate path.
func (s *Session) teardown() { s.closeSession(true) }

func (s *Session) closeSession(notifyTeardown bool) {
	if s.dead {
		return
	}
	s.clearTimers()
	s.dead = true
	close(s.closed)
	if s.onTeardown != nil {
		s.onTeardown(s)
	}
	if s.onAPState != nil {
		s.onAPState(s.statusLocked())
	}
	// 59d0b0 emits ent0 after session-table removal. In contrast,
	// 59d250 only deletes: Reset's ent2 already notified its listeners.
	if notifyTeardown && s.onEntTeardown != nil {
		s.onEntTeardown(s)
	}
	s.releaseFSMCounts()
}

// enterRun fires ent event 1 (session entered RUN) to the registered
// listeners (multi_link / apmngr / uac_nms_report registered ent 1 handlers).
func (s *Session) enterRun() error {
	// 663cf0: APs without either dual-link capability are forced master.
	if s.apEntry != nil && !s.apEntry.HasCapability(4) && !s.apEntry.HasCapability(51) {
		s.multiLink, s.multiLinkSet = 1, true
	}
	if s.onAPState != nil {
		v := s.statusLocked()
		v.enteringRun = true
		v.Online = true
		v.State = StateNames[StateRun]
		s.onAPState(v)
	}
	if s.onEnterRun != nil {
		return s.onEnterRun(s)
	}
	return nil
}

// enterReset fires ent events 0/2 (reset) listeners (apmngr enter_reset cb).
func (s *Session) enterReset() error {
	s.setState(StateReset)
	if s.onAPState != nil {
		s.onAPState(s.statusLocked())
	}
	if s.onEnterReset != nil {
		return s.onEnterReset(s)
	}
	return nil
}

// delete removes the session from the engine's session table.
func (s *Session) delete() {
	if s.dead {
		return
	}
	// Deletion closes the epoch without adding a second ent0 after ent2.
	s.closeSession(false)
	if s.onDelete != nil {
		s.onDelete(s)
	}
}

// gate mirrors the ac_msg_pretreat FSM gate (event 1 RECV_PKT_CHECK with the
// msg type as argument) — returns error when the state rejects the message.
func (s *Session) gate(msgType uint32) error {
	return s.processEvent(&Event{ID: EventRecvPktCheck, MsgType: msgType})
}

// recvResult fires CHECK_PASSED / CHECK_FAILED with the request msg type
// (ac_msg_handle: local_21c = 3|2, local_218 = msg type).
func (s *Session) recvResult(msgType uint32, ok bool) error {
	id := uint32(EventCheckFailed)
	if ok {
		id = EventCheckPassed
	}
	return s.processEvent(&Event{ID: id, MsgType: msgType})
}

// NoteSeq mirrors ac_msg_handle bookkeeping: remember the request seq and the
// assembled response. Original ac_msg_handle@59270c resends it only on a
// duplicate request; its outbound request timer does not retry responses.
func (s *Session) NoteSeq(reqSeq uint8, rsp []byte) {
	s.LastReqSeq = int(reqSeq)
	s.LastRspBuf = rsp
}

// String for logs.
func (s *Session) String() string {
	return fmt.Sprintf("{%s state=%s}", s.Addr, StateNames[s.State])
}

// VerifySeqWindow mirrors ac_msg_pretreat's "illegal request sequence" rule:
// a request whose seq trails LastReqSeq by < 0x80 (or jumps ahead by > 0x80)
// is dropped. LastReqSeq == -1 (none yet) accepts everything.
func (s *Session) VerifySeqWindow(seq uint8) bool {
	if s.LastReqSeq == -1 {
		return true
	}
	last := s.LastReqSeq
	if int(last) < int(seq) && 0x80 < int(seq)-last {
		return false
	}
	if int(seq) < int(last) && int(last)-int(seq) < 0x80 {
		return false
	}
	return true
}

// DuplicateReq mirrors ac_msg_handle's same-seq retransmission handling:
// a request with seq == LastReqSeq and a stored response is answered by
// re-sending that response (ac_packet_buf_send).
func (s *Session) DuplicateReq(seq uint8) bool {
	return s.LastReqSeq != -1 && int(seq) == s.LastReqSeq && s.LastRspBuf != nil
}

// ParseRequest is a small helper the engine uses on raw datagrams.
func ParseRequest(b []byte) (*capwap.ParsedPacket, error) {
	return capwap.ParsePacket(b)
}

// cw_fsm_stat_dec@59cd98 returns joined/RUN occupancy on destruction.
// Track this session's increments rather than subtracting another AP's count
// when a logical child or a pre-Join failure did not acquire that occupancy.
func (s *Session) countJoin() {
	if !s.countedJoin {
		s.countedJoin = true
		s.acData.JoinCount.Add(1)
	}
}
func (s *Session) countRun() {
	if !s.countedRun {
		s.countedRun = true
		s.acData.RunCount.Add(1)
	}
}
func (s *Session) leaveRunCount() {
	if s.countedRun {
		s.countedRun = false
		s.acData.RunCount.Add(^uint32(0))
	}
}
func (s *Session) releaseFSMCounts() {
	if s.countedJoin {
		s.countedJoin = false
		s.acData.JoinCount.Add(^uint32(0))
	}
	s.leaveRunCount()
}
