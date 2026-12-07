package cweng

import "uacgo/capwap"

// wserv / rdmngr subsystems.
//
// Registry evidence (registry.tsv): uac_wservice registers msg 5 (cfg status)
// listener at priority 100; rdmngr registers msg 3 (join, 0x73=115),
// msg 5 (0x5a=90) and msg 9 (0x5a). These registrations do not
// authorize copying the .data sample RF/service configuration into replies.

// WlanService mirrors one wserv_tbl row (SSID service).
type WlanService struct {
	WservID uint8
	RadioID uint8
	SSID    [32]byte // fixed 32-byte field in the wire format
	// wsrv para 0x09 header fields (semantics from wserv_tbl usage; wire
	// order per cw_priv_wsrv_para_parse @0x5ce6f8)
	Para PrivWsrvParaFields
	Tail []byte
}

// PrivWsrvParaFields are the 9 header bytes of the 0x09/0x63 elements.
type PrivWsrvParaFields struct {
	A       uint8
	B       uint8
	C       uint16
	D       uint16
	E, F, G uint8
}

// RadioConfig mirrors one rdmngrTable row subset (radio parameters).
type RadioConfig struct {
	RadioID uint8
	HasAdv  bool
	AdvRd   capwap.PrivAdvRdPara
	Rate    capwap.PrivRate
}

// WserviceConfig is the config-source interface for the wserv/rdmngr handlers.
type WserviceConfig interface {
	WlanServices(st APStatus) []WlanService
	Radios(st APStatus) []RadioConfig
}

// RegisterWserviceHandlers preserves the embedding API; desired RF/WLAN
// configuration is sent by the RUN producers, not in Join/Config replies.
// V4 rdmngr Config listener@612030 is a no-op; Join@612038 learns b2 AX
// defaults (already materialized by ParseAPEntry/finalizeRadioCapabilities).
func (e *Engine) RegisterWserviceHandlers(_ WserviceConfig) {
	e.wservice = true
	e.Register(5, 90, "rdmngr_cfg_status", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { return true })
	e.Register(3, 115, "rdmngr_join", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { return true })
	e.Register(5, 100, "uac_wserv_cfg_status", handleWlanConfigStatus)
}

// _uac_wserv_pkt_wlan_list_proc@5e78b0: 1e is an AP inventory report
// (operation1), not the desired SSID list. Legacy APs receive operation2
// for the reported rows; cap4/51 APs keep them for master/checksum sync.
func handleWlanConfigStatus(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
	b, ok := firstPrivateElement(req, 0x1e)
	if !ok {
		return true
	}
	report, err := capwap.ParsePrivWlanList(b)
	if err != nil || report.A != 1 || report.B == 0 {
		return true
	}
	if ctx.Session != nil && ctx.Session.apEntry != nil && (ctx.Session.apEntry.HasCapability(4) || ctx.Session.apEntry.HasCapability(51)) {
		return true
	}
	report.A = 2
	rsp.Elements = append(rsp.Elements, vendorElement(0x1e, report.AssembleValue()))
	return true
}
