package admin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"uacgo/cweng"
)

func TestManagementRegionMatchesOriginalParentSnapshotAndDBWrites(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-management-region-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Role                 uint8
			Recipient, Supported bool
			ParentCap            bool `json:"parent_capability65"`
			Missing              bool `json:"missing_parent"`
			Failed               bool `json:"submission_failed"`
			Writes, Packets      []uint8
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 120 {
		t.Fatal("missing original region evidence", err)
	}
	m, e := testController(t)
	path := filepath.Join(t.TempDir(), "apdb.json")
	if err := os.WriteFile(path, []byte(`{"ap_list":[{"id":1,"models":[{"hwver":"1.0","region_list":[{"region_code":7}]}]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := cweng.LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	e.UseAPDB(db)
	for _, row := range evidence.Rows {
		// Native recipient filtering and the final sender are substituted
		// in the oracle. Compare the complete selection/write stage here.
		if !row.Recipient || row.Role == 5 || row.Role == 7 || row.Failed {
			continue
		}
		ap := frequencyRoleAP(row.Role, cweng.APStatus{ID: "child", ModelID: 1, HardwareVersion: "1.0"}, "parent")
		if !row.Supported {
			ap.ModelID = 2
		}
		parent := cweng.APStatus{ID: "parent", EntryID: 2}
		if row.ParentCap {
			parent.GeneralCapabilities = []uint32{0, 0, 2}
		}
		m.inventoryMu.Lock()
		m.mu.Lock()
		m.identities[ap.ID] = apIdentity{ID: 1, NativeChecksum: &NativeAPChecksumState{Region: 3}}
		m.identities[parent.ID] = apIdentity{ID: 2, NativeChecksum: &NativeAPChecksumState{Region: 7}}
		m.known[parent.ID] = parent
		if row.Missing {
			delete(m.known, parent.ID)
		}
		input := uint8(9)
		got, err := m.masterRegionLocked(ap, APOptions{RegionCode: &input})
		stored := m.identities[ap.ID].NativeChecksum.Region
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		if row.Missing {
			if err == nil {
				t.Fatal("missing CAP accepted", row)
			}
			continue
		}
		if err != nil || len(row.Packets) != 1 || got != row.Packets[0] {
			t.Fatal("original packet snapshot differs", row, got, err)
		}
		want := input
		if len(row.Writes) > 0 {
			want = row.Writes[0]
		}
		if stored != want {
			t.Fatal("original retained write differs", row, stored, want)
		}
	}
}

func TestManagementRegionPersistenceFailureKeepsNativeMemoryWrite(t *testing.T) {
	m, e := testController(t)
	// Missing model means the native membership predicate returns false.
	e.UseAPDB(&cweng.APDB{})
	ap := frequencyRoleAP(4, cweng.APStatus{ID: "child"}, "parent")
	m.identities[ap.ID] = apIdentity{ID: 1, NativeChecksum: &NativeAPChecksumState{Region: 3}}
	m.identities["parent"] = apIdentity{ID: 2, NativeChecksum: &NativeAPChecksumState{Region: 7}}
	m.known["parent"] = cweng.APStatus{ID: "parent", GeneralCapabilities: []uint32{0, 0, 2}}
	// A directory at the JSON destination fails the durable rename only.
	if err := os.Remove(m.inventoryPath()); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.inventoryPath(), 0700); err != nil {
		t.Fatal(err)
	}
	m.inventoryMu.Lock()
	m.mu.Lock()
	got, err := m.masterRegionLocked(ap, APOptions{})
	stored := m.identities[ap.ID].NativeChecksum.Region
	m.mu.Unlock()
	m.inventoryMu.Unlock()
	if err != nil || got != 3 || stored != 0 {
		t.Fatal("persistence failure undid DB write or suppressed native source snapshot", got, stored, err)
	}
}

func TestManagementRegionReplayUsesRetainedDBAndDoesNotWaitForACK(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25, 0, 2}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.identities[ap.ID] = apIdentity{ID: ap.EntryID, NativeChecksum: &NativeAPChecksumState{Region: 7}}
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	first := waitMasterRFPacket(t, entered)
	m.mu.Lock()
	pending := m.runtimeControls[ap.ID+"/ap-settings"].Pending
	m.mu.Unlock()
	// Echo's independent manager event may already have completed; the
	// base and region packet receipts must both remain outstanding.
	if pending < 2 {
		t.Fatal("region callback waited for base ACK", pending)
	}
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	got := privateValues(f, 0x98)
	if len(got) != 1 || len(got[0]) != 1 || got[0][0] != 7 {
		t.Fatal("retained region omitted without explicit override", got)
	}
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	if len(privateValues(f, 0x98)) != 1 {
		t.Fatal("poll replayed region")
	}
}

func TestManagementEarlySubmissionFailureDoesNotMutateRegion(t *testing.T) {
	m, _, _, ap, cfg := sendTimingFixture(t)
	// Keep an active DB view but remove the live session reference to
	// force an immediate QueueAP failure rather than an offline no-op.
	b, _ := json.Marshal(ap)
	ap = cweng.APStatus{}
	if err := json.Unmarshal(b, &ap); err != nil {
		t.Fatal(err)
	}
	ap.GeneralCapabilities = []uint32{1 << 4, 0, 2}
	region := uint8(7)
	cfg.APDefaults.RegionCode = &region
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.identities[ap.ID] = apIdentity{ID: ap.EntryID, NativeChecksum: &NativeAPChecksumState{Region: 3}}
	m.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, cfg); err == nil {
		t.Fatal("detached base accepted")
	}
	m.mu.Lock()
	got := m.identities[ap.ID].NativeChecksum.Region
	m.mu.Unlock()
	if got != 3 {
		t.Fatal("region DB write ran before failed base", got)
	}
}
