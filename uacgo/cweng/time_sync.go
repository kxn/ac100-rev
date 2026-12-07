package cweng

import (
	"context"
	"encoding/binary"
	"fmt"
	"time"
	"uacgo/capwap"
)

// QueueTimeSync is shared by the drift report and the master's registered
// ac_passthrough callback. No JSON reply is requested; CAPWAP still uses ACK.
func (e *Engine) QueueTimeSync(ctx context.Context, ap APStatus) (*CommandTicket, error) {
	if !ap.SupportsTDCP() {
		return nil, nil
	}
	seq := e.nextTDCPSequence()
	body := timeSyncJSON(time.Now())
	raw := binary.BigEndian.AppendUint32(nil, seq)
	raw = binary.BigEndian.AppendUint32(raw, uint32(len(body)))
	raw = append(raw, 0)
	raw = append(raw, body...)
	ticket, err := e.QueueAP(ctx, ap, 7, []capwap.Element{vendorElement(0x83, raw)})
	if err != nil {
		e.Events.Context(ctx, "tdcp.time_sync_failed", "ap_id", ap.ID, "error", errorText(err))
	} else {
		e.Events.Context(ctx, "tdcp.time_sync_queued", "ap_id", ap.ID, "transaction", seq)
	}
	return ticket, err
}

// V4's signed g_send_tdcp_request_id is shared by RPC, notifications and
// clock sync. 50b4d0 increments, then BLEZ@50b4d4 resets overflow to1.
func (e *Engine) nextTDCPSequence() uint32 {
	for {
		previous := e.tdcpSeq.Load()
		seq := previous + 1
		if seq == 0 || seq > 0x7fffffff {
			seq = 1
		}
		if e.tdcpSeq.CompareAndSwap(previous, seq) {
			return seq
		}
	}
}

// timeSyncJSON mirrors ac_passthrough_time_stamp_sync_to_ap: method must be
// "do", date is local YYYY/MM/DD, and time is epoch+1 second.
func timeSyncJSON(now time.Time) []byte {
	t := now.Add(time.Second)
	return []byte(fmt.Sprintf(`{"method":"do","system":{"set_time":{"date":"%s","time":"%d"}}}`, t.Format("2006/01/02"), t.Unix()))
}
