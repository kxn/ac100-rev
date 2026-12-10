package admin

import "net/http"

func (m *Manager) logLevelHTTP(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Level string `json:"level"`
	}
	if err := decodeManagement(w, r, &request); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if !m.eventsEnabled() {
		jsonReply(w, 409, map[string]string{"error": "结构化日志未启用；需要启动参数 --event-log"})
		return
	}
	if err := m.engine.Events.SetLevel(request.Level); err != nil {
		jsonReply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 200, map[string]any{"level": m.engine.Events.Level(), "stats": m.engine.Events.Stats(), "restart_required": false})
}
