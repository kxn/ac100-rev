package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"uacgo/cweng"
)

// Read-only diagnostics expose selected management fields, never the AP's
// complete native configuration (which may contain usernames and passwords).
func managementProjection(raw json.RawMessage) (map[string]any, error) {
	if err := modelResult(raw); err != nil {
		return nil, err
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	out := map[string]any{}
	var visit func(string, any)
	visit = func(path string, v any) {
		switch row := v.(type) {
		case map[string]any:
			for key, value := range row {
				lower := strings.ToLower(key)
				if strings.Contains(lower, "password") || strings.Contains(lower, "passwd") || strings.Contains(lower, "secret") || strings.Contains(lower, "token") || strings.Contains(lower, "username") {
					continue
				}
				next := key
				if path != "" {
					next = path + "." + key
				}
				switch value.(type) {
				case map[string]any, []any:
					visit(next, value)
				default:
					for _, part := range []string{"keep_alive", "keepalive", "echo", "heartbeat", "idle", "offline", "fallback", "discovery", "led"} {
						if strings.Contains(lower, part) {
							out[next] = value
							break
						}
					}
				}
			}
		case []any:
			for i, value := range row {
				visit(fmt.Sprintf("%s[%d]", path, i), value)
			}
		}
	}
	visit("", root)
	return out, nil
}
func (m *Manager) managementStateHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	raw, err := m.engine.RequestJSON(ctx, r.PathValue("id"), json.RawMessage(`{"method":"get","capwap":{"name":"fit_specific"}}`))
	if err != nil {
		jsonReply(w, 502, map[string]string{"error": err.Error()})
		return
	}
	fields, err := managementProjection(raw)
	if err != nil {
		jsonReply(w, 502, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 200, map[string]any{"fields": fields, "received_at": time.Now()})
}

// These dynamic network sections are present in the AP's model.xml. Read
// them separately: one unsupported section must not hide the other. WAN
// status need not describe a Fit AP's LAN uplink, so retain the source and
// never turn a missing/configured speed into a measured Ethernet rate.
func (m *Manager) networkStateHTTP(w http.ResponseWriter, r *http.Request) {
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
	ctx, cancel := context.WithTimeout(cweng.PinAP(r.Context(), ap), 16*time.Second)
	defer cancel()
	sections := map[string]any{}
	for _, name := range []string{"lan_status", "wan_status"} {
		query, stop := context.WithTimeout(ctx, 8*time.Second)
		body, _ := json.Marshal(map[string]any{"method": "get", "network": map[string]string{"name": name}})
		raw, err := m.engine.RequestJSON(m.commandContext(query, ap, 0, "diagnostic_read_network_status"), ap.ID, body)
		stop()
		if err == nil {
			err = modelResult(raw)
		}
		var reply struct {
			Network map[string]json.RawMessage `json:"network"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &reply)
		}
		value := reply.Network[name]
		if err == nil && (len(value) == 0 || string(value) == "null") {
			err = errNativeModelUnavailable
		}
		if err != nil {
			sections[name] = map[string]string{"error": err.Error()}
		} else {
			sections[name] = map[string]any{"value": value}
		}
		m.event("ap.network_state_read", "ap_id", ap.ID, "session", ap.ConnectedAt, "section", name, "error", eventError(err))
	}
	jsonReply(w, 200, map[string]any{"ap_id": ap.ID, "session": ap.ConnectedAt, "sections": sections, "received_at": time.Now(), "source": "AP native network model; WAN may not be the uplink"})
}
