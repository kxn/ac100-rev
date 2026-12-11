package admin

import (
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestNetworkStateReadsOnlyNamedStatusAndKeepsUnknownRate(t *testing.T) {
	var requests atomic.Int32
	m, _, ap := nativeModelAP(t, func(body json.RawMessage) json.RawMessage {
		requests.Add(1)
		var q struct {
			Method  string
			Network struct{ Name string }
		}
		if err := json.Unmarshal(body, &q); err != nil || q.Method != "get" {
			t.Errorf("non-read diagnostic: %s", body)
		}
		if q.Network.Name == "lan_status" {
			return json.RawMessage(`{"error_code":0,"network":{"lan_status":{"ipaddr":"192.0.2.10"}},"password":"must-not-return"}`)
		}
		if q.Network.Name != "wan_status" {
			t.Errorf("unexpected section: %s", body)
		}
		return json.RawMessage(`{"error_code":-40105}`)
	})
	before, _ := json.Marshal(m.snapshot())
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/aps/"+ap.ID+"/network-state", nil))
	var got struct {
		Sections map[string]struct {
			Value map[string]any
			Error string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || requests.Load() != 2 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	if got.Sections["lan_status"].Value["ipaddr"] != "192.0.2.10" || got.Sections["wan_status"].Error == "" {
		t.Fatal(w.Body.String())
	}
	if _, ok := got.Sections["lan_status"].Value["speed"]; ok {
		t.Fatal("invented speed")
	}
	var root map[string]any
	json.Unmarshal(w.Body.Bytes(), &root)
	if root["password"] != nil {
		t.Fatal("unrelated model data leaked")
	}
	after, _ := json.Marshal(m.snapshot())
	if string(before) != string(after) {
		t.Fatal("read changed config")
	}
}
