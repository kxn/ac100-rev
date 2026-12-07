package cweng

import "uacgo/capwap"

// Production _apmngr_pkt_join_req_listen@555d80. The .data test packet's
// CW version, fixed SN digest and config-type record are not emitted here.
func v4JoinEnvelopes(mac [6]byte, caps []uint32) [][]byte {
	envs := [][]byte{vendorElement(0x1d, []byte{0, 0, 0, 2}).Value}
	if hasV4CapMask(caps, 2, 0x400) {
		envs = append(envs, vendorElement(0x1b, mac[:]).Value)
	}
	return envs
}

// Defaults@52a9a4 OR all literal registrations in the V4 module init chain.
// Later 1.4.4/V6 bitmap bits must not be copied into this reference profile.
var v4ACCapabilityWords = []uint32{0xef67ffdf, 0x8f3a1e67, 0x000abfee, 0}

// main@40a2c0 initializes wservice, then wportal, then Mesh. The registry
// preserves this first-registration order (95,2,44), not numerical sorting.
func v4ACSubCapabilities() []byte {
	v := capwap.AppendUint16BE(nil, 3)
	for _, row := range []struct {
		typ  uint16
		bits byte
	}{{95, 2}, {2, 3}, {44, 0x27}} {
		v = capwap.AppendUint16BE(v, row.typ)
		v = capwap.AppendUint16BE(v, 1)
		v = append(v, row.bits)
	}
	return v
}

func hasV4CapMask(caps []uint32, word int, mask uint32) bool {
	return word >= 0 && word < len(caps) && caps[word]&mask != 0
}

// setV4BalanceBit mirrors balance callback@458cb4: bit0 of the SECOND
// u32 is the enabled value; the first u32 is a mask selecting valid fields.
func setV4BalanceBit(env []byte, on bool) {
	if len(env) != 18 || capwap.Uint16BE(env[4:]) != 0x26 || capwap.Uint16BE(env[6:]) != 0x26 || capwap.Uint16BE(env[8:]) != 8 {
		return
	}
	if on {
		env[17] |= 1
	} else {
		env[17] &^= 1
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
