package cweng

import (
	"context"
	"encoding/binary"
	"uacgo/capwap"
)

// private76/subtype16 is NOT a discovery row. The wire is count16 followed
// by 13-byte entries, expanded by V4 57bd6c into 16-byte C structs.
type MeshOperationStatus struct {
	MAC              [6]byte
	Product, Enabled uint8
	Policy           uint32
	State            uint8
}

type meshOperationStatus = MeshOperationStatus

func parseMeshOperationStatus(b []byte) ([]meshOperationStatus, error) {
	if len(b) < 2 || len(b) != 2+int(binary.BigEndian.Uint16(b))*13 {
		return nil, capwap.ErrLenMismatch
	}
	rows := make([]meshOperationStatus, 0, int(binary.BigEndian.Uint16(b)))
	for b = b[2:]; len(b) > 0; b = b[13:] {
		var row meshOperationStatus
		copy(row.MAC[:], b[:6])
		row.Product, row.Enabled, row.Policy, row.State = b[6], b[7], binary.BigEndian.Uint32(b[8:12]), b[12]
		rows = append(rows, row)
	}
	return rows, nil
}

func meshReoperations(rows []meshOperationStatus) (pair, unpair [][6]byte) {
	for _, r := range rows {
		want := r.Product == 1 || (r.Product == 0 || r.Product == 3) && r.Policy&1 != 0
		if want && r.Enabled == 0 && (r.State == 1 || r.State == 2) && len(pair) < 50 {
			pair = append(pair, r.MAC)
		}
		if !want && r.State == 3 && len(unpair) < 50 {
			unpair = append(unpair, r.MAC)
		}
	}
	return
}

// _mesh_pkt_wtp_event_req_listen@4c2520 handles subtype16 outside the
// active discovery-list branch. It sends pair(type2) before unpair(type9),
// both through serv_packet_send(...,1).
func (e *Engine) meshReoperationReport(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
	s := ctx.Session
	if s == nil || s.apEntry == nil || s.meshParent != nil || s.apEntry.MeshParent != "" || !s.apEntry.HasCapability(44) || e.MeshSettings == nil {
		return true
	}
	global, _ := e.MeshSettings(s.statusLocked())
	if !global {
		return true
	}
	b, ok := firstPrivateElement(req, 0x76)
	if !ok {
		return true
	}
	records, err := capwap.ParseVendorList(b)
	if err != nil {
		return true
	}
	// In 4c2520 a discovery list during the global scanning stage takes
	// the discovery-DB branch instead of ordinary subtype16 reoperations.
	if e.MeshDiscoveryActive != nil && e.MeshDiscoveryActive(sessionID(s)) {
		for _, record := range records {
			if record.Type == 1 {
				return true
			}
		}
	}
	for _, record := range records {
		if record.Type != 0x16 {
			continue
		}
		rows, err := parseMeshOperationStatus(record.Value)
		if err != nil {
			return true
		}
		pair, unpair := meshReoperations(rows)
		for i, macs := range [][][6]byte{pair, unpair} {
			if len(macs) == 0 {
				continue
			}
			value := binary.BigEndian.AppendUint16(nil, uint16(len(macs)))
			for _, mac := range macs {
				value = append(value, mac[:]...)
			}
			typ := uint16(2)
			if i == 1 {
				typ = 9
			}
			if _, err := e.QueueAP(context.Background(), s.statusLocked(), 7, []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: typ, Value: value}})}); err != nil {
				e.Events.Event("mesh.reoperation_queue_failed", "ap_id", sessionID(s), "type", typ, "error", err.Error())
			}
		}
		return true
	}
	return true
}
