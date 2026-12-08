package admin

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestChecksumCapabilitySelectionMatchesOriginalSender(t *testing.T) {
	b, err := os.ReadFile("../../docs/checksum-dispatch-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Timer, Cap4, Cap51, Master bool
			Lookup4                    bool `json:"lookup4_error"`
			Lookup51                   bool `json:"lookup51_error"`
			SendError                  bool `json:"send_error"`
			Trace                      [][]json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 128 {
		t.Fatal("missing native checksum dispatch vectors", err)
	}
	count := 0
	for _, row := range evidence.Rows {
		if row.Timer || row.Lookup4 || row.Lookup51 || row.SendError {
			continue
		}
		count++
		ap := cweng.APStatus{Online: true, GeneralCapabilities: []uint32{0, 0}, MultiLinkSet: true}
		if row.Master {
			ap.MultiLink = 1
		}
		if row.Cap4 {
			ap.GeneralCapabilities[0] |= 1 << 4
		}
		if row.Cap51 {
			ap.GeneralCapabilities[1] |= 1 << 19
		}
		got := ap.SupportsConfigurationChecksum() && ap.ConfigurationActive()
		want := false
		for _, call := range row.Trace {
			var kind string
			_ = json.Unmarshal(call[0], &kind)
			want = want || kind == "send"
		}
		if got != want {
			t.Fatal("native recipient gate differs", row, got)
		}
	}
	if count != 8 {
		t.Fatal(count)
	}
}

func TestImmediateAPDoesNotReceiveChecksumOrWaitForCacheSettlement(t *testing.T) {
	m, e := testController(t)
	f, ap := newImmediateAP(t, e)
	if ap.SupportsConfigurationChecksum() || !ap.ConfigurationActive() {
		t.Fatal("invalid immediate AP fixture", ap)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s := Service{ID: "old", SSID: "Old", Security: "open", Enabled: true, Radios: RadioList{1}}
	cfg := Config{Version: 1, Services: []Service{s}}
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	if m.assigned(ap.ID, s.ID, 1) != 1 {
		t.Fatal("immediate service not assigned")
	}
	f.mu.Lock()
	active := f.active[[2]byte{1, 1}]
	f.mu.Unlock()
	if active != "Old" {
		t.Fatal("command ACK did not make legacy service active", active)
	}
	cfg.Version = 2
	cfg.Services[0].Enabled = false
	cfg.Services[0].Deleting = true
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	if m.assigned(ap.ID, s.ID, 1) != 0 {
		t.Fatal("immediate DELETE retained its slot for a nonexistent deferred commit")
	}
	m.mu.Lock()
	_, waiting := m.settling[ap.ID]
	settled := m.settledVersions[ap.ID]
	m.mu.Unlock()
	if waiting || settled != 2 {
		t.Fatal("legacy batch kept the cache delay", waiting, settled)
	}
	for _, kind := range sendTimingEvents(f) {
		if kind == 0x41 {
			t.Fatal("unsupported checksum marker was sent")
		}
	}
}

func TestImmediateAPFailureAndStaleContextCannotReleaseReservations(t *testing.T) {
	m, e := testController(t)
	f, ap := newImmediateAP(t, e)
	m.known[ap.ID] = ap
	m.assignments = WLANAssignments{ap.ID: {"old": {1: 1}}}
	m.owned = map[string]map[uint8]map[uint8]bool{ap.ID: {1: {1: true}}}
	m.pendingDeletes = map[string]map[string]map[uint8]uint8{ap.ID: {"old": {1: 1}}}
	cfg := Config{Services: []Service{{ID: "old", SSID: "Old", Security: "open", Radios: RadioList{1}}}}
	ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
	m.mu.Lock()
	m.invalidateMasterPolicyLocked(ap.ID)
	m.mu.Unlock()
	m.commitAP(ctx, ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 1 {
		t.Fatal("stale batch released old reservation")
	}
	m.status[ap.ID+"/ap-settings"] = ApplyStatus{State: "failed", At: time.Now()}
	m.commitAP(context.Background(), ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 1 {
		t.Fatal("failed command allowed immediate completion")
	}
	if len(sendTimingEvents(f)) != 0 {
		t.Fatal("failed/stale legacy batch sent a commit")
	}
}

func TestChecksumAPCompletesLogicalSlotReleaseWithoutFixedDelay(t *testing.T) {
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := Config{Version: 1, Services: []Service{{ID: "old", SSID: "Old", Security: "open", Enabled: true, Radios: RadioList{1}}}}
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	cfg.Version = 2
	cfg.Services[0].Enabled = false
	cfg.Services[0].Deleting = true
	m.config = cfg
	m.reconcileAP(ctx, ap, cfg)
	expireChecksumTimers(t, m)
	if m.assigned(ap.ID, "old", 1) != 0 {
		t.Fatal("acknowledged DELETE retained an artificial reservation timer")
	}
	m.mu.Lock()
	_, waiting := m.settling[ap.ID]
	settled := m.settled[ap.ID]
	m.mu.Unlock()
	if waiting || settled == "" {
		t.Fatal("acknowledged controller batch did not complete")
	}
	markers := 0
	for _, kind := range sendTimingEvents(f) {
		if kind == 0x41 {
			markers++
		}
	}
	if markers != 2 {
		t.Fatal("checksum AP did not receive both markers", markers)
	}
}

func TestImmediateSettlementPersistenceFailureRetriesWithoutMarker(t *testing.T) {
	m, e := testController(t)
	f, ap := newImmediateAP(t, e)
	m.known[ap.ID] = ap
	m.assignments = WLANAssignments{ap.ID: {"old": {1: 1}}}
	m.owned = map[string]map[uint8]map[uint8]bool{ap.ID: {1: {1: true}}}
	m.pendingDeletes = map[string]map[string]map[uint8]uint8{ap.ID: {"old": {1: 1}}}
	cfg := Config{Version: 2}
	saved := m.path
	block := t.TempDir() + "/file"
	if err := os.WriteFile(block, []byte("not-a-directory"), 0600); err != nil {
		t.Fatal(err)
	}
	m.path = block + "/controller.json"
	m.commitAP(context.Background(), ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 1 || m.status[ap.ID+"/configuration-commit"].State != "failed" {
		t.Fatal("failed durable completion released slot or reported success")
	}
	m.path = saved
	m.commitAP(context.Background(), ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 0 || m.status[ap.ID+"/configuration-commit"].State != "acknowledged" {
		t.Fatal("durable completion retry did not recover its state")
	}
	for _, kind := range sendTimingEvents(f) {
		if kind == 0x41 {
			t.Fatal("local completion retry manufactured an unsupported marker")
		}
	}
}
