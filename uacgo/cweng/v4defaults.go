package cweng

import "uacgo/capwap"

// V4 control-plane defaults, copied verbatim from the vendor's own
// cw_join_rsp / cw_cfg_rsp fixtures.  The original AC is a pure V4
// controller; these envelopes are part of every V4 Join and Config Status
// response.  They are kept separate from the V6 profile, which must never be
// mixed into a V4 session.
func v4JoinEnvelopes(mac [6]byte, caps []uint32) [][]byte {
	envs := [][]byte{
		capwap.VendorEnvelopeValue(0x12345678, 0,
			[]capwap.PrivElementValue{{Type: 0, Value: []byte{0, 1, 0, 1}}}),
	}
	// _apmngr_pkt_join_req_listen@0x555d80 adds 0x1b only when capability
	// word 2 has mask 0x400.  A request without 0x32 keeps the fixture's
	// unconditional 0x1b so older captures still round-trip.
	if caps == nil || hasV4CapMask(caps, 2, 0x400) {
		envs = append(envs, capwap.VendorEnvelopeValue(0x12345678, 0x1b,
			[]capwap.PrivElementValue{{Type: 0x1b, Value: []byte{mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]}}}))
	}
	envs = append(envs,
		capwap.VendorEnvelopeValue(0x12345678, 0x12,
			[]capwap.PrivElementValue{{Type: 0x12, Value: []byte{
				0xd4, 0x1d, 0x8c, 0xd9, 0x8f, 0x00, 0xb2, 0x04,
				0xe9, 0x80, 0x09, 0x98, 0xec, 0xf8, 0x42, 0x7e,
				0x1e, 0x4a, 0x1b, 0x03, 0xd1, 0xb6, 0xcd, 0x8a,
				0x17, 0x4a, 0x82, 0x6f, 0x76, 0xe0, 0x09, 0xf4}}}),
		capwap.VendorEnvelopeValue(0x12345678, 0x1d,
			[]capwap.PrivElementValue{{Type: 0x1d, Value: []byte{0, 0, 0, 2}}}),
		capwap.VendorEnvelopeValue(0x12345678, 0x27,
			[]capwap.PrivElementValue{{Type: 0x27, Value: []byte{0, 0, 0, 0}}}),
	)
	return envs
}

// v4ACCapabilityWords is the AC capability bitmap observed in the live
// AC100 V4 Join response (before-coldstart.pcap frame 21).  Only APs that
// advertise public 0x32 receive it; the 3007 fixture request does not.
var v4ACCapabilityWords = []uint32{0xef67ffdf, 0xaf3a1e67, 0x980ebfee, 0x000000dc}

func hasV4CapMask(caps []uint32, word int, mask uint32) bool {
	return word >= 0 && word < len(caps) && caps[word]&mask != 0
}

func v4CfgStatusEnvelopes() [][]byte {
	return [][]byte{
		capwap.VendorEnvelopeValue(0x12345678, 0x05,
			[]capwap.PrivElementValue{{Type: 0x05, Value: []byte{0, 0, 0, 10, 0, 0, 0, 6}}}),
		capwap.VendorEnvelopeValue(0x12345678, 0x30,
			[]capwap.PrivElementValue{{Type: 0x30, Value: []byte{0, 0, 0, 0}}}),
		capwap.VendorEnvelopeValue(0x12345678, 0x1e,
			[]capwap.PrivElementValue{{Type: 0x1e, Value: []byte{
				0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x01,
				0x01, 0x30, 0x30, 0x5f, 0x59, 0x58, 0x4a, 0x5f,
				0xe4, 0xb8, 0xad, 0xe6, 0x96, 0x87, 0x5f, 0x55,
				0x54, 0x46, 0x38, 0, 0, 0, 0, 0, 0, 0, 0, 0,
				0, 0, 0, 0, 0}}}),
		capwap.VendorEnvelopeValue(0x12345678, 0x26,
			[]capwap.PrivElementValue{{Type: 0x26, Value: []byte{0, 0, 0, 0x3f, 0, 0, 0, 0x3e}}}),
	}
}

func joinCapabilities(req *capwap.ParsedPacket) []uint32 {
	for _, el := range req.Elements {
		if el.Type != 0x32 || len(el.Value)%4 != 0 || len(el.Value) == 0 {
			continue
		}
		out := make([]uint32, 0, len(el.Value)/4)
		for b := el.Value; len(b) >= 4; b = b[4:] {
			out = append(out, capwap.Uint32BE(b))
		}
		return out
	}
	return nil
}

// setV4BalanceBit toggles bit 0 of the first word in the 0x26 private
// envelope, matching balance_capwap_callback_cfg_status_request_listen.
func setV4BalanceBit(env []byte, on bool) {
	if len(env) < 14 || capwap.Uint16BE(env[4:]) != 0x26 || capwap.Uint16BE(env[6:]) != 0x26 || capwap.Uint16BE(env[8:]) < 4 {
		return
	}
	v := env[10:]
	if on {
		v[0] |= 1
	} else {
		v[0] &^= 1
	}
}
