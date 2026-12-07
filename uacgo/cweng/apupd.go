package cweng

import (
	"time"
	"uacgo/capwap"
)

// V6 uses AC-initiated sequential msg15 chunks acknowledged by msg16, not
// client-offset pulls. Confirm must authorize a scheduled, model-matched image.
// Called under the AP session lock: never call engine/session readers here.
type ImageConfirm func(ap string, connection time.Time, identifier []byte) (capwap.ImageInformation, error)

type ImageAction func(ap string, connection time.Time, action capwap.PrivSubFirmwareAction) (*capwap.PrivSubFirmwareAction, error)

// ImageInfoConfirm reports the AP's 0xaf/0xb0 acknowledgement. The original
// compares it against the pending transfer; a mismatch aborts without reset.
type ImageInfoConfirm func(ap string, connection time.Time, info capwap.PrivLargeFirmwareInfo) error
type ImageSubInfoConfirm func(ap string, connection time.Time, info capwap.PrivSubFirmwareInfo) error

// ImageResult reports the public 0x21 SKU result and private 0x1c image
// update result from msg16. Non-zero values make the original send Reset
// Request (msg17); callers must not call back into the engine here.
type ImageResult func(ap string, connection time.Time, result, code uint32)

// ImageHooks groups the V4 apupd response callbacks. Nil hooks are ignored.
type ImageHooks struct {
	Join         func(APStatus, []byte)
	Action       ImageAction
	LargeInfo    ImageInfoConfirm
	SubImageInfo ImageSubInfoConfirm
	Result       ImageResult
}

func (e *Engine) RegisterImageActions(h ImageHooks) {
	e.Register(3, 100, "apupd_join_confirmation", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if !successfulResponse(rsp) || h.Join == nil {
			return true
		}
		el, ok := elementOf(req, 0x27)
		if !ok {
			return true
		}
		descriptor, err := capwap.ParseWTPDescriptor(el.Value)
		if err != nil {
			return true
		}
		for _, sub := range descriptor.SubElements {
			if sub.Type == 1 {
				if len(sub.Value) == 14 {
					h.Join(ctx.Session.statusLocked(), append([]byte(nil), sub.Value...))
				}
				break
			}
		}
		return true
	})
	handleAction := func(ctx *Ctx, req *capwap.ParsedPacket, reply *capwap.ParsedPacket) bool {
		b, ok := firstPrivateElement(req, 0xb1)
		if !ok {
			return false
		}
		p, err := capwap.ParsePrivSubFirmwareAction(b)
		if err != nil || h.Action == nil {
			return true // The original sends no result code on this path.
		}
		out, err := h.Action(sessionID(ctx.Session), ctx.Session.Created, *p)
		if err != nil || reply == nil || out == nil {
			return true
		}
		reply.Elements = append(reply.Elements, capwap.Element{Type: 0x25,
			Value: capwap.VendorEnvelopeValue(0x12345678, 0xb1,
				[]capwap.PrivElementValue{{Type: 0xb1, Value: out.AssembleValue()}})})
		return true
	}

	e.Register(capwap.MsgConfigurationUpdateResponse, 100, "apupd_config_update_response", func(ctx *Ctx, req, _ *capwap.ParsedPacket) bool {
		// 0xaf is a metadata acknowledgement; the original also falls through
		// to a 0xb1 action carried in the same packet.
		if b, ok := firstPrivateElement(req, 0xaf); ok && h.LargeInfo != nil {
			if info, err := capwap.ParsePrivLargeFirmwareInfo(b); err == nil {
				if err = h.LargeInfo(sessionID(ctx.Session), ctx.Session.Created, *info); err != nil {
					return true
				}
			}
		}
		handleAction(ctx, req, nil)
		return true
	})

	e.Register(capwap.MsgImageDataResponse, 1, "apupd_image_response", func(ctx *Ctx, req, _ *capwap.ParsedPacket) bool {
		// Strict original order: 0xb0, then 0xb1, then 0x1c + 0x21.
		if b, ok := firstPrivateElement(req, 0xb0); ok {
			if h.SubImageInfo != nil && len(b) > 0 {
				if info, err := capwap.ParsePrivSubFirmwareInfo(b); err == nil {
					if err = h.SubImageInfo(sessionID(ctx.Session), ctx.Session.Created, *info); err != nil {
						return true
					}
				}
			}
			return true
		}
		if handleAction(ctx, req, nil) {
			return true
		}
		resultEl, hasResult := firstPrivateElement(req, 0x1c)
		codeEl, hasCode := elementOf(req, 0x21)
		if hasResult && len(resultEl) != 4 {
			return true
		}
		if !hasResult || !hasCode || len(codeEl.Value) != 4 {
			return true
		}
		if h.Result != nil {
			h.Result(sessionID(ctx.Session), ctx.Session.Created,
				uint32(resultEl[0])<<24|uint32(resultEl[1])<<16|uint32(resultEl[2])<<8|uint32(resultEl[3]),
				uint32(codeEl.Value[0])<<24|uint32(codeEl.Value[1])<<16|uint32(codeEl.Value[2])<<8|uint32(codeEl.Value[3]))
		}
		return true
	})

	e.Register(capwap.MsgImageDataRequest, 2, "apupd_sub_image_action", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		handleAction(ctx, req, rsp)
		return true
	})
}

func (e *Engine) RegisterUpdHandlers(confirm ImageConfirm) {
	e.Register(capwap.MsgImageDataRequest, 1, "apupd_image_request", func(ctx *Ctx, req, rsp *capwap.ParsedPacket) bool {
		if _, hasAction := firstPrivateElement(req, 0xb1); hasAction {
			return true
		}
		id, identified := elementOf(req, 0x19)
		_, initiate := elementOf(req, 0x1b)
		if !identified || !initiate || len(id.Value) != 18 || confirm == nil {
			appendResultCode(rsp, 0x10)
			return true
		}
		info, err := confirm(sessionID(ctx.Session), ctx.Session.Created, append([]byte{}, id.Value...))
		if err != nil {
			appendResultCode(rsp, 0x10)
			return true
		}
		appendResultCode(rsp, 0)
		rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x1a, Value: info.AssembleValue()})
		return true
	})
}
func elementOf(p *capwap.ParsedPacket, t uint16) (capwap.Element, bool) {
	for _, el := range p.Elements {
		if el.Type == t {
			return el, true
		}
	}
	return capwap.Element{}, false
}
func appendResultCode(rsp *capwap.ParsedPacket, code uint32) {
	rsp.Elements = append(rsp.Elements, capwap.Element{Type: 0x21, Value: capwap.AppendUint32BE(nil, code)})
}
