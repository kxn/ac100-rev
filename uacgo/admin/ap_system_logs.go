package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"uacgo/cweng"
)

// The AP web UI reads logs with the read_logs action, not the syslog settings
// table. Keep this a bounded, on-demand diagnostic; never enable/clear logs.
func (m *Manager) apSystemLogsHTTP(w http.ResponseWriter, r *http.Request) {
	page, limit := 1, 20
	for _, p := range []struct {
		key  string
		dest *int
		max  int
	}{{"page", &page, 100000}, {"limit", &limit, 50}} {
		if text := r.URL.Query().Get(p.key); text != "" {
			n, err := strconv.Atoi(text)
			if err != nil || n < 1 || n > p.max {
				jsonReply(w, 400, map[string]string{"error": fmt.Sprintf("%s must be 1..%d", p.key, p.max)})
				return
			}
			*p.dest = n
		}
	}
	var ap cweng.APStatus
	for _, candidate := range m.APs() {
		if candidate.ID == r.PathValue("id") && candidate.Online {
			ap = candidate
			break
		}
	}
	if ap.ID == "" {
		jsonReply(w, 404, map[string]string{"error": "AP offline or unknown"})
		return
	}
	ctx, cancel := context.WithTimeout(cweng.PinAP(r.Context(), ap), 8*time.Second)
	defer cancel()
	ctx = m.commandContext(ctx, ap, 0, "diagnostic_read_ap_logs")
	body := json.RawMessage(fmt.Sprintf(`{"method":"do","system":{"read_logs":{"page":"%d","num_per_page":"%d"}}}`, page, limit))
	started := time.Now()
	raw, err := m.engine.RequestJSON(ctx, ap.ID, body)
	if err == nil {
		err = modelResult(raw)
	}
	var reply struct {
		Total json.RawMessage     `json:"total"`
		Logs  []map[string]string `json:"syslog"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &reply)
	}
	if err == nil && reply.Logs == nil {
		err = errNativeModelUnavailable
	}
	m.event("ap.system_logs_read", "ap_id", ap.ID, "session", ap.ConnectedAt, "page", page, "limit", limit, "records", len(reply.Logs), "elapsed_ms", time.Since(started).Milliseconds(), "error", eventError(err))
	if err != nil {
		jsonReply(w, 502, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 200, map[string]any{"ap_id": ap.ID, "session": ap.ConnectedAt, "page": page, "limit": limit, "total": reply.Total, "syslog": reply.Logs})
}
