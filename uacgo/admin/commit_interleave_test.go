package admin

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func reserveCommitDelete(m *Manager, ap cweng.APStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.assignments = WLANAssignments{ap.ID: {"old": {1: 1}}}
	m.owned = map[string]map[uint8]map[uint8]bool{ap.ID: {1: {1: true}}}
	m.pendingDeletes = map[string]map[string]map[uint8]uint8{ap.ID: {"old": {1: 1}}}
}

func TestCommitLateMarkerACKCannotCompleteNewBatchRevision(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	reserveCommitDelete(m, ap)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx, _, _ = m.masterPolicyContext(ctx, ap)
	entered, release := holdInterleaveACK(t, f)
	done := make(chan struct{})
	go func() { defer close(done); m.commitAP(ctx, ap, cfg) }()
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("commit did not reach marker ACK")
	}
	m.dirtyAP(ap.ID) // Same master/connection, but another configuration batch.
	release(packet)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old commit did not finish")
	}
	m.mu.Lock()
	stale := m.applied[ap.ID+"/configuration-commit"] != "" || m.settled[ap.ID] != "" || len(m.settling) != 0
	m.mu.Unlock()
	if stale || m.assigned(ap.ID, "old", 1) != 1 {
		t.Fatal("old marker ACK completed newer slot work")
	}
	m.commitAP(ctx, ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 0 {
		t.Fatal("current batch ACK did not release slot")
	}
}

func TestCommitDurabilityRetryDoesNotResendAcknowledgedMarkerAfterBackoff(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	reserveCommitDelete(m, ap)
	path := m.path
	block := t.TempDir() + "/file"
	if err := os.WriteFile(block, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	m.path = block + "/controller.json"
	m.commitAP(context.Background(), ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 1 {
		t.Fatal("failed durable release lost reservation")
	}
	m.mu.Lock()
	key := ap.ID + "/configuration-commit"
	st := m.status[key]
	if st.State != "failed" {
		m.mu.Unlock()
		t.Fatal("missing persistence failure", st)
	}
	st.At = time.Now().Add(-31 * time.Second)
	m.status[key] = st
	m.mu.Unlock()
	m.path = path
	m.commitAP(context.Background(), ap, cfg)
	if m.assigned(ap.ID, "old", 1) != 0 || m.status[key].State != "acknowledged" {
		t.Fatal("durability retry did not finish")
	}
	markers := 0
	for _, typ := range sendTimingEvents(f) {
		if typ == 0x41 {
			markers++
		}
	}
	if markers != 1 {
		t.Fatal("local persistence retry resent an acknowledged marker", markers)
	}
}

func TestCommitSettlementRejectsChangedEpochRevisionAndConnection(t *testing.T) {
	for _, change := range []string{"epoch", "revision", "connection", "standby", "version"} {
		t.Run(change, func(t *testing.T) {
			m, _, _, ap, _ := sendTimingFixture(t)
			reserveCommitDelete(m, ap)
			old := commitSettlement{Version: "old", Connection: ap.ConnectedAt, Generation: m.masterPolicyGenerations[ap.ID], Revision: m.batchRevision[ap.ID]}
			version := "old"
			m.mu.Lock()
			switch change {
			case "epoch":
				m.invalidateMasterPolicyLocked(ap.ID)
			case "revision":
				m.batchRevision[ap.ID]++
			case "connection":
				current := ap
				current.ConnectedAt = current.ConnectedAt.Add(time.Second)
				m.known[ap.ID] = current
			case "standby":
				current := ap
				current.MultiLinkSet, current.MultiLink = true, 2
				m.known[ap.ID] = current
			case "version":
				version = "new"
			}
			m.settling[ap.ID] = old // Model a late publisher restoring the old record.
			m.mu.Unlock()
			if err := m.settleWLANs(ap.ID, version, ap.ConnectedAt); err != nil {
				t.Fatal(err)
			}
			if m.assigned(ap.ID, "old", 1) != 1 {
				t.Fatal("stale settlement freed a current slot", change)
			}
		})
	}
}

func TestCommitSlotReuseBeforeAPCacheDeliveryMatchesOriginalCache(t *testing.T) {
	b, err := os.ReadFile("../../docs/wlan-cache-reuse-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		AP []struct {
			Slot, Conflict, Delivery int
			Methods                  []int
			Token                    byte `json:"active_token"`
		}
		AC []struct {
			Slot        int
			Used        bool
			VLANFailure bool `json:"vlan_failure"`
			SQLFailure  bool `json:"sql_failure"`
			Raw         string
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.AP) != 96 || len(evidence.AC) != 24 {
		t.Fatal("missing original cache/removal cases", err)
	}
	for _, row := range evidence.AC {
		if row.Used {
			// The original callback has cleared its used byte before return,
			// even though AP notification/driver delivery has not occurred.
			if len(row.Raw) != 12 || row.Raw[:2] != "00" {
				t.Fatal("original slot was not removed synchronously", row)
			}
		}
	}
	for _, delivery := range []int{0, 1} {
		matched := false
		for _, row := range evidence.AP {
			if row.Slot == 1 && row.Conflict == -1 && row.Delivery == delivery && len(row.Methods) == 2 && row.Methods[0] == 2 && row.Methods[1] == 0 {
				matched = row.Token == 2
			}
		}
		if !matched {
			t.Fatal("missing native delete/add delivery order", delivery)
		}
		m, e := testController(t)
		f, ap := newDeferredAP(t, e)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		old := Service{ID: "old", SSID: "Old", Enabled: true, Security: "open", Radios: RadioList{1}}
		cfg := Config{Version: 1, Services: []Service{old}}
		m.config = cfg
		m.reconcileAP(ctx, ap, cfg)
		expireChecksumTimers(t, m)
		f.mu.Lock()
		f.holdCache = true
		f.mu.Unlock()
		old.Enabled, old.Deleting = false, true
		cfg = Config{Version: 2, Services: []Service{old}}
		m.config = cfg
		m.reconcileAP(ctx, ap, cfg)
		expireChecksumTimers(t, m)
		if m.assigned(ap.ID, "old", 1) != 0 {
			cancel()
			t.Fatal("logical slot waited for AP application")
		}
		f.mu.Lock()
		if f.active[[2]byte{1, 1}] != "Old" {
			f.mu.Unlock()
			cancel()
			t.Fatal("test failed to withhold AP event delivery")
		}
		if delivery == 1 {
			f.effectCacheLocked()
		}
		f.mu.Unlock()
		cfg = Config{Version: 3, Services: []Service{old, {ID: "new", SSID: "New", Enabled: true, Security: "open", Radios: RadioList{1}}}}
		m.config = cfg
		m.reconcileAP(ctx, ap, cfg)
		expireChecksumTimers(t, m)
		if m.assigned(ap.ID, "new", 1) != 1 {
			cancel()
			t.Fatal("ACKed slot could not be reused")
		}
		f.mu.Lock()
		f.effectCacheLocked()
		got := f.active[[2]byte{1, 1}]
		f.mu.Unlock()
		cancel()
		if got != "New" {
			t.Fatal("late cache event resurrected the removed WLAN", got)
		}
	}
}
