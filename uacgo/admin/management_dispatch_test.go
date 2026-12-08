package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func waitManagementReceipts(t *testing.T, m *Manager, ap cweng.APStatus) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		m.mu.Lock()
		flight := m.runtimeControls[ap.ID+"/ap-settings"]
		done := flight != nil && flight.Pending == 0
		m.mu.Unlock()
		if done {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("management packet/timer receipts did not finish")
		case <-tick.C:
		}
	}
}

func TestManagementFieldsAndLAGMatchOriginalSenders(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-management-master-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Account []struct {
			Account  bool `json:"account_capability"`
			Elements []struct {
				Type  uint16
				Kind  uint16
				Value string
			}
		}
		LAG []struct {
			Ports  []uint8
			Values []string
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Account) != 2 || len(evidence.LAG) != 6 {
		t.Fatal("missing native field evidence", err)
	}
	echo, keep, miss, idle, on := uint8(19), uint32(30), uint32(9), uint32(3600), true
	for _, row := range evidence.Account {
		ap := cweng.APStatus{}
		if row.Account {
			ap.GeneralCapabilities = []uint32{0, 0, 1 << 15}
		}
		els, err := managementElements(APOptions{EchoSeconds: &echo, ClientKeepAlive: &keep, EchoMisses: &miss, ClientIdle: &idle, OfflineSelfManage: &on, Account: &APAccount{Username: "audit-user", Password: "audit-password"}}, ap)
		if err != nil || len(els) != len(row.Elements) {
			t.Fatal(els, err)
		}
		for i, want := range row.Elements {
			value := els[i].Value
			if els[i].Type == 0x25 {
				if capwap.Uint16BE(value[6:8]) != want.Kind {
					t.Fatal("native private order differs", i, els[i], want)
				}
				value = value[10:]
			}
			if els[i].Type != want.Type || hex.EncodeToString(value) != want.Value {
				t.Fatal("native base value/order differs", i, els[i], want)
			}
		}
	}
	for _, row := range evidence.LAG {
		els, err := managementElements(APOptions{LAG: &APLAG{Enabled: len(row.Ports) > 0, Mode: 1, Ports: row.Ports}}, cweng.APStatus{GeneralCapabilities: []uint32{0, 0, 1 << 7}})
		if err != nil || len(els) != 1 || hex.EncodeToString(els[0].Value[10:]) != row.Values[0] {
			t.Fatal("LAG port bytes differ", els, row, err)
		}
	}
}

func TestManagementMasterSubmitsStagesBeforeACKAndRetainsAllRejections(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25, 0, 1<<1 | 1<<7}
	region := uint8(1)
	cfg.APDefaults.LAG = &APLAG{Enabled: true, Mode: 1, Ports: []uint8{103, 104}}
	cfg.APDefaults.RegionCode = &region
	m.mu.Lock()
	m.known[ap.ID], m.config = ap, cfg
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	f.mu.Lock()
	f.rejectPrivate, f.rejectCount = 0xa3, 1
	f.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- m.applyAPManagement(context.Background(), ap, cfg) }()
	first := waitMasterRFPacket(t, entered)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("management waited for AP ACK")
	}
	m.mu.Lock()
	flight := m.runtimeControls[ap.ID+"/ap-settings"]
	pending := flight.Pending
	m.mu.Unlock()
	if !flight.Submitted || pending < 3 || flight.CallbackError != nil {
		t.Fatal("LAG/region not submitted before base ACK", flight, pending)
	}
	m.applyBalance(context.Background(), ap, cfg)
	m.applyReporting(context.Background(), ap, cfg)
	if !m.applyMobility(context.Background(), ap, cfg) {
		t.Fatal("management stalled roaming callback")
	}
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	m.mu.Lock()
	state := m.status[ap.ID+"/ap-settings"]
	pending = flight.Pending
	state.At = time.Now().Add(-time.Hour)
	m.status[ap.ID+"/ap-settings"] = state
	m.mu.Unlock()
	if state.State != "rejected" || pending != 0 {
		t.Fatal("later success erased rejection or lost timer receipt", state, pending)
	}
	before := sendTimingEvents(f)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal("late rejection became callback result", err)
	}
	checksumReceiptBarrier(t, m, ap)
	if got := sendTimingEvents(f); !reflect.DeepEqual(got, before) {
		t.Fatal("poll retried consumed management callback", got, before)
	}
	if want := []uint16{5, 0x3c, 0xc, 0x17, 0xa3, 0x98, 0x26, 0x55, 0x66, 0x57}; !reflect.DeepEqual(before, want) {
		t.Fatal("management stage order differs", before, want)
	}
}

func TestManagementMasterResyncKeepsAcceptedStagesButNewMasterReplays(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	m.masterTimeSyncNeeded(ap)
	entered, _ := holdInterleaveACK(t, f)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	first := waitMasterRFPacket(t, entered)
	m.mu.Lock()
	old := m.runtimeControls[ap.ID+"/ap-settings"]
	m.mu.Unlock()
	m.resyncConfiguration(ap)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	same := m.runtimeControls[ap.ID+"/ap-settings"] == old
	m.mu.Unlock()
	if !same {
		t.Fatal("same-master resync duplicated accepted management stages")
	}
	m.masterTimeSyncNeeded(ap)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	m.mu.Lock()
	state := m.status[ap.ID+"/ap-settings"]
	m.mu.Unlock()
	if state.State != "acknowledged" {
		t.Fatal("old receipt overwrote replacement callback", state)
	}
	if got := sendTimingEvents(f); !reflect.DeepEqual(got, []uint16{5, 0x3c, 0xc, 0x17, 5, 0x3c, 0xc, 0x17}) {
		t.Fatal("master replay count differs", got)
	}
}

func TestManagementMasterQueueFailureStopsTailAndConsumesCallback(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, cfg); err == nil {
		t.Fatal("base queue failure did not short-circuit")
	}
	m.mu.Lock()
	flight := m.runtimeControls[ap.ID+"/ap-settings"]
	m.mu.Unlock()
	if flight.Pending != 0 || flight.CallbackError == nil {
		t.Fatal("failed base continued timer or subcommands", flight)
	}
	if err := m.applyAPManagement(context.Background(), ap, cfg); err == nil {
		t.Fatal("consumed failure was forgotten")
	}
	m.mu.Lock()
	same := m.runtimeControls[ap.ID+"/ap-settings"] == flight
	m.mu.Unlock()
	if !same || len(sendTimingEvents(f)) != 0 {
		t.Fatal("poll revived failed base submission")
	}
}
