package admin

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func (m *Manager) applyTelemetry(ctx context.Context, ap cweng.APStatus) {
	ctx, generation, current := m.masterPolicyContext(ctx, ap)
	if !current {
		return
	}
	if !ap.SupportsTDCP() {
		return
	}
	key := ap.ID + "/wireless-reporting"
	version := ap.ConnectedAt.Format(time.RFC3339Nano)
	m.mu.Lock()
	previous := m.status[key]
	done := m.applied[key] == version && (previous.State != "failed" || time.Since(previous.At) < 30*time.Second)
	m.mu.Unlock()
	if done {
		return
	}
	err := m.requestTelemetry(ctx, ap.ID)

	state := ApplyStatus{AP: ap.ID, Service: "wireless-reporting", State: "acknowledged", At: time.Now()}
	if err != nil {
		state.State = "failed"
		state.Error = err.Error()
	}
	m.mu.Lock()
	if !m.masterPolicyCurrentLocked(ap, generation) {
		m.mu.Unlock()
		return
	}
	m.status[key] = state
	m.applied[key] = version
	m.mu.Unlock()
}

func (m *Manager) requestTelemetry(ctx context.Context, id string) error {
	// V6 baseline frame70 action, sent through capability49 TDCP transport.
	return m.reportAction(ctx, id, "on", "begin_report")
}

func (m *Manager) reportAction(ctx context.Context, id, enable, action string) error {
	ctx = m.itemContext(ctx, "telemetry:"+action)
	body := []byte(fmt.Sprintf(`{"method":"do","nms_report":{"nms_report_action":{"type":"all","enable":"%s","action":"%s"}}}`, enable, action))
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return m.engine.NotifyJSON(c, id, body)
}

func (m *Manager) refreshAPHTTP(w http.ResponseWriter, r *http.Request) {
	if err := m.reportAction(r.Context(), r.PathValue("id"), "off", "stop_report"); err != nil {
		jsonReply(w, 502, map[string]string{"error": err.Error()})
		return
	}
	if err := m.requestTelemetry(r.Context(), r.PathValue("id")); err != nil {
		jsonReply(w, 502, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 202, map[string]string{"status": "requested"})
}

// The V6 AC ends configuration synchronization with a 16-byte opaque checksum.
// MD5 here is the vendor's configuration marker, not a security primitive.
func (m *Manager) checkpoint(ctx context.Context, id string, v any, ap ...cweng.APStatus) error {
	sum, native := v.([16]byte)
	if !native {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		sum = md5.Sum(b)
	}
	var err error
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	elements := []capwap.Element{{Type: 0x25, Value: capwap.VendorEnvelopeValue(0x12345678, 0x41, []capwap.PrivElementValue{{Type: 0x41, Value: sum[:]}})}}
	if len(ap) > 0 {
		c, generation, current := m.masterPolicyContext(c, ap[0])
		if !current {
			return fmt.Errorf("AP master callback superseded")
		}
		m.mu.Lock()
		if !m.masterPolicyCurrentLocked(ap[0], generation) {
			m.mu.Unlock()
			return fmt.Errorf("AP master callback superseded")
		}
		err = m.engine.SetDesiredConfigChecksum(ap[0].ID, sum)
		var ticket *cweng.CommandTicket
		if err == nil {
			ticket, err = m.engine.QueueChecksumSnapshot(c, ap[0], sum)
		}
		m.mu.Unlock()
		if err == nil {
			_, err = ticket.Wait(c)
		}
	} else {
		if err = m.engine.SetDesiredConfigChecksum(id, sum); err == nil {
			_, err = m.engine.Request(c, id, 7, elements)
		}
	}
	return err
}
