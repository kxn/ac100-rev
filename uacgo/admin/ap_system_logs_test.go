package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAPSystemLogsReadUsesBoundedReadAction(t *testing.T) {
	var requests atomic.Int32
	m, _, ap := nativeModelAP(t, func(body json.RawMessage) json.RawMessage {
		requests.Add(1)
		var got struct {
			Method string
			System struct {
				Read map[string]string `json:"read_logs"`
			}
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Method != "do" || got.System.Read["page"] != "2" || got.System.Read["num_per_page"] != "10" {
			t.Errorf("unexpected model operation: %s", body)
		}
		return json.RawMessage(`{"error_code":0,"total":"12","syslog":[{"log_1":"<4>time[WLAN]station left"}],"unrelated_secret":"must-not-return"}`)
	})
	for _, query := range []string{"?limit=0", "?limit=51", "?page=-1", "?page=999999"} {
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, localLogRead("/api/aps/"+ap.ID+"/system-logs"+query))
		if w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid arguments reached AP")
	}
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, localLogRead("/api/aps/"+ap.ID+"/system-logs?page=2&limit=10"))
	var got map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got["syslog"] == nil || got["unrelated_secret"] != nil || requests.Load() != 1 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
}

func TestAPSystemLogsMissingDataIsNotSuccessfulEmptyLog(t *testing.T) {
	m, _, ap := nativeModelAP(t, func(body json.RawMessage) json.RawMessage { return json.RawMessage(`{"error_code":0}`) })
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, localLogRead("/api/aps/"+ap.ID+"/system-logs"))
	if w.Code != 502 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func localLogRead(path string) *http.Request {
	r := httptest.NewRequest("GET", "http://localhost"+path, nil)
	r.RemoteAddr = "127.0.0.1:12345"
	return r
}
