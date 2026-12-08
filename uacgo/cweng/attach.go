package cweng

import (
	"time"
	"uacgo/capwap"
)

// Attach-flow handlers mirroring the vendor listener chains (registry.tsv):
//
//	msg 1  discovery:  acpdt(200: name/acdesc/radios/ctrl-addr)
//	                   + apmngr(255: 0x25 priv 0x90)
//	msg 3  join:       acpdt(200: result-code/acdesc/name/radios/ecn/
//	                         ctrl-addr/local-addr) + apmngr(120: priv 0x1b/0x8f/0x1d)
//	msg 5  cfg status: apmngr(80: account/timers/software-switches),
//	                  wserv(100), acpdt(200: decrypt/fallback/AC-list)
//	msg 11 cse:        (no listeners — empty response, fixture cw_cse_rsp)
//	msg 13 echo:       apmngr(120): no elements (keep-alive only)
//
// Internal .data example packets validate codecs only. Runtime policies below
// are derived from the production functions, including their source order.

// IdentityProvider supplies the runtime values the binary pulls from its
// config store (uc_conf / profile / DBs). The Go version loads them from
// files (see cmd/acd).
type IdentityProvider interface {
	ACDescriptor() capwap.ACDescriptor
	ACName() string
	ACMAC() [6]byte
	ControlAddress() ([4]byte, uint16)
	LocalAddress() [4]byte
	Radios() [][2]uint8 // {radio_id, type-mask}
	// EnvelopeValues returns verbatim 0x25 envelope value bytes per message
	// type (the binary builds these from per-AP DB state; the data-driven
	// equivalent reads them from the config store).
	Envelope(msgType uint32) [][]byte
	CfgStatusFixed() CfgStatusFixed
}

// CfgStatusFixed carries the config-status response values the binary reads
// from config (capwap timers 0x000c, decrypt period 0x0010, idle timeout
// 0x0017, wtp fallback 0x0028; fixture cw_cfg_rsp values noted inline).
type CfgStatusFixed struct {
	DiscoveryTimer uint8 // fixture 0x14 (20s)
	EchoTimer      uint8 // fixture 0x14 (20s)
	DecryptPeriod  [3]byte
	IdleTimeout    uint32
	WTPFallback    uint8
	ACIPv4List     [][4]byte
}

// RegisterAttachHandlers follows the production listener priorities. The
// firmware's .data example packets are codec fixtures, not response policies.
func (e *Engine) RegisterAttachHandlers(id IdentityProvider) {
	addControllerInfo := func(rsp *capwap.ParsedPacket) {
		d := id.ACDescriptor()
		d.ActiveStas = e.ActiveAPCount()
		if e.ActiveStationCount != nil {
			d.Stations = uint16(min(65535, max(0, e.ActiveStationCount())))
		}
		rsp.Elements = append(rsp.Elements,
			capwap.Element{Type: 4, Value: []byte(id.ACName())},
			capwap.Element{Type: 1, Value: d.AssembleValue()})
	}
	addControlAddress := func(rsp *capwap.ParsedPacket) {
		ip, _ := id.ControlAddress()
		n := e.ActiveAPCount()
		// FUN_665344: this u16 is the number of active WTPs, not UDP port.
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0xa, Value: []byte{ip[0], ip[1], ip[2], ip[3], byte(n >> 8), byte(n)}})
	}
	addRadios := func(rsp *capwap.ParsedPacket) {
		for _, r := range id.Radios() {
			rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x418, Value: []byte{r[0], 0, 0, 0, r[1]}})
		}
	}
	e.Register(1, 200, "acpdt_discovery", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		addControllerInfo(rsp)
		addRadios(rsp)
		addControlAddress(rsp)
		return true
	})
	e.Register(1, 255, "apmngr_discovery_roles", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		// 557ee0 -> 57ec14(2): table_id=1, parameter-capability=3.
		v := []byte{2, 0, 0, 1, 1, 1, 0, 4, 0, 0, 0, 3}
		rsp.Elements = append(rsp.Elements, vendorElement(0x90, v))
		if e.OnDiscoveryAP != nil && e.apdb != nil && ctx.Peer != nil {
			ap, err := ParseAPEntry(req)
			if err == nil && ctx.MeshParent != "" {
				if ap.MAC == "" {
					ap.MAC = ctx.WTPMAC
				}
				if ap.MeshParent != "" && ap.MeshParent != ctx.MeshParent {
					setStationResult(rsp, 1)
					return true
				}
				ap.MeshParent = ctx.MeshParent
			}
			if err == nil && ap.MAC != "" && ap.HardwareVersion != "" {
				e.apdb.ResolveIdentity(ap)
				e.apdb.ResolveCapabilities(ap)
				e.apdb.ResolveHDAP(ap)
				if len(ap.Capabilities) > 0 {
					temporary := newSession(ctx.Peer, e.acData)
					temporary.apEntry = ap
					status := temporary.statusLocked()
					status.liveSession = nil
					status.ConnectedAt = time.Time{}
					status.State = "DISCOVERY"
					status.Encapsulated = ctx.MeshParent != ""
					if err = e.OnDiscoveryAP(status); err != nil {
						setStationResult(rsp, 1)
					}
				}
			}
		}
		return true
	})
	e.Register(3, 120, "apmngr_join_response", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) {
			return true
		}
		caps := joinCapabilities(req)
		v := []byte{}
		for _, w := range v4ACCapabilityWords {
			v = capwap.AppendUint32BE(v, w)
		}
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x32, Value: v})
		if hasV4CapMask(caps, 1, 1<<26) {
			rsp.Elements = append(rsp.Elements, vendorElement(0x8f, v4ACSubCapabilities()))
		}
		for _, v := range v4JoinEnvelopes(id.ACMAC(), caps) {
			rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x25, Value: v})
		}
		return true
	})
	e.Register(3, 200, "acpdt_join", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) {
			return true
		}
		addControllerInfo(rsp)
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x35, Value: []byte{0}})
		ip := id.LocalAddress()
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x1e, Value: ip[:]})
		addControlAddress(rsp)
		addRadios(rsp)
		return true
	})
	e.Register(5, 80, "apmngr_cfg_status", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if e.APAccount != nil {
			if account := e.APAccount(sessionID(ctx.Session)); account != nil {
				rsp.Elements = append(rsp.Elements, vendorElement(0x3d, account.AssembleValue()))
			}
		}
		c := id.CfgStatusFixed()
		if e.APConfigTimers != nil {
			echo, _ := e.APConfigTimers(ctx.Session.statusLocked())
			c.EchoTimer = echo
			// Private05's miss count configures the AP's peer watchdog.
			// AC setup keeps its independent native limit of five misses.
		}
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0xc, Value: []byte{c.DiscoveryTimer, c.EchoTimer}})
		// _apmngr_pkt_set_arg_timer updates the AC's watchdog immediately.
		ctx.Session.EchoInterval = int(c.EchoTimer)
		v := capwap.AppendUint32BE(nil, 0x6f)
		v = capwap.AppendUint32BE(v, 0x2e)
		env := vendorElement(0x26, v)
		if e.V4BalanceEnabled != nil {
			setV4BalanceBit(env.Value, e.V4BalanceEnabled(sessionID(ctx.Session)))
		}
		rsp.Elements = append(rsp.Elements, env)
		return true
	})
	// Embedders without a service provider still process the AP's inventory;
	// an empty desired database is not an instruction to send an empty delete.
	e.Register(5, 100, "wservice_inventory_fallback", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if e.wservice {
			return true
		}
		return handleWlanConfigStatus(ctx, req, rsp)
	})
	e.Register(5, 200, "acpdt_configuration", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		c := id.CfgStatusFixed()
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x10, Value: c.DecryptPeriod[:]}, capwap.Element{Type: 0x28, Value: []byte{c.WTPFallback}})
		var ips []byte
		for _, ip := range c.ACIPv4List {
			ips = append(ips, ip[:]...)
		}
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 2, Value: ips})
		return true
	})
	e.Register(13, 120, "apmngr_echo", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if b, ok := firstPrivateElement(req, 0x38); ok {
			if status, err := ParseLEDStatus(b); err == nil {
				if ctx.Session.apEntry != nil {
					ctx.Session.apEntry.LEDStatus = status
				}
				if e.OnLEDStatus != nil {
					e.OnLEDStatus(sessionID(ctx.Session), ctx.Session.Created, status)
				}
			}
		}
		return true
	})
}

// ac_msg_handle@59270c consumes Join's private86 before serv_mngr_handle.
// This is transport preprocessing, outside the priority-sorted listener chain.
func (s *Session) applyJoinTransportParameters(req *capwap.ParsedPacket) {
	if b, ok := firstPrivateElement(req, 0x86); ok {
		if p, err := capwap.ParsePrivRetransmit(b); err == nil {
			s.RetransInterval = int(p.Interval) * 1000
			s.RetransMax = int(p.MaxRetries)
			s.RetransMode = p.Mode
			s.retransmitReported = true
		}
	}
}

func vendorElement(typ uint16, value []byte) capwap.Element {
	return capwap.Element{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, typ, []capwap.PrivElementValue{{Type: typ, Value: value}})}
}
func cloneBytes(b []byte) []byte { return append([]byte(nil), b...) }

// Count the active/master AP database view without acquiring AP mutexes.
// A physical RUN session in standby is not an active WTP (6632bc).
func (e *Engine) ActiveAPCount() uint16 {
	e.meshMu.Lock()
	defer e.meshMu.Unlock()
	count := 0
	for _, row := range e.meshAPs {
		if row.AP.ConfigurationActive() {
			count++
		}
	}
	return uint16(min(65535, count))
}
