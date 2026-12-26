package jcs

import (
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// waitJCS waits for Serve to publish the socket instead of relying on a
// fixed delay that becomes flaky when the package runs under CPU load.
func waitJCS(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", path, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("JCS socket %s did not become ready: %v", path, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Server/client over a real AF_UNIX socket: register a handler, call it,
// get the JSON response; unknown keyword errors.
func TestServerCall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jcs.service.srv.uac")
	s := NewServer()
	s.Register("apmng_set.ap_list", Handler(func(req json.RawMessage) (any, error) {
		resp := map[string]any{"error_code": 0}
		return resp, nil
	}))
	serving := make(chan string)
	go func() { serving <- "up"; _ = s.Serve(path) }()
	<-serving
	waitJCS(t, path)

	resp, err := Call(path, "get", "apmng_set", "ap_list", nil)
	if err != nil {
		t.Fatal(err)
	}
	if indexOf(resp, "error_code") < 0 {
		t.Fatalf("response = %s", resp)
	}

	resp2, err := Call(path, "get", "nosuch", "kw", nil)
	if err != nil || indexOf(resp2, "no handler") < 0 {
		t.Fatalf("unknown keyword: %s %v", resp2, err)
	}
	s.Close()
}

func indexOf(b []byte, s string) int {
	for i := 0; i+len(s) <= len(b); i++ {
		if string(b[i:i+len(s)]) == s {
			return i
		}
	}
	return -1
}
