package admin

import (
	"context"
	"uacgo/capwap"
	"uacgo/cweng"
)

// _usb_multilink_callback_usb_wtp_add@5e68f0 has priority123, between
// Mesh125 and management121. Its cap100 sender uses mask0x15f0000.
// USB must not share the base request's ACK or failure boundary.
func (m *Manager) applyUSB(ctx context.Context, ap cweng.APStatus) {
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	var delivery *runtimeControlDelivery
	if ap.HasCapability(100) && runtimeControlRecipient(ap) {
		// This callback queries the current USB DB at submission, not the
		// snapshot with which a previously started RF batch was launched.
		o, err := effectiveAPOptions(m.config, ap)
		if err == nil && o.USB != nil {
			el := privateSetting(0xd7, []byte{0, 1, 0, 2, 0, 1, boolean(*o.USB)})
			delivery, _ = m.queueRuntimeControlLocked(ctx, ap, "usb", *o.USB, []capwap.Element{el}, false)
		}
	}
	m.mu.Unlock()
	m.observeRuntimeControl(delivery)
}
