package admin

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"uacgo/cweng"
	"uacgo/internal/eventlog"
)

func TestLogLevelSwitchDoesNotChangeWirelessConfiguration(t *testing.T) {
	l, err := eventlog.Open(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	m, _ := testController(t, func(e *cweng.Engine) { e.Events = l })
	before, _ := json.Marshal(m.snapshot())
	for _, tc := range []struct {
		body  string
		code  int
		level string
	}{{`{"level":"normal"}`, 200, "normal"}, {`{"level":"invalid"}`, 400, "normal"}, {`{"level":"debug"}`, 200, "debug"}, {`{"level":"normal"}`, 200, "normal"}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "http://localhost/api/observability", strings.NewReader(tc.body))
		m.Handler().ServeHTTP(w, r)
		if w.Code != tc.code || l.Level() != tc.level {
			t.Fatal(w.Code, w.Body.String(), l.Level())
		}
	}
	after, _ := json.Marshal(m.snapshot())
	if string(before) != string(after) {
		t.Fatal("log switch changed wireless config")
	}
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/observability", nil))
	if !strings.Contains(w.Body.String(), `"level":"normal"`) {
		t.Fatal(w.Body.String())
	}
}

func TestLogLevelDisabledAndCrossOrigin(t *testing.T) {
	m, _ := testController(t)
	for _, cross := range []bool{false, true} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "http://localhost/api/observability", strings.NewReader(`{"level":"debug"}`))
		want := 409
		if cross {
			r.Header.Set("Origin", "http://other.example")
			want = 403
		}
		m.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
