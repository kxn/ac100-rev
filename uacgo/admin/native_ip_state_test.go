package admin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"uacgo/cweng"
)

type nativeIPOracleState struct {
	Active []struct {
		Slot   uint8
		Record string
	}
	Free      []uint8
	Collected []string
	MD5       string
}

type nativeIPOracle struct {
	Rows []struct {
		Kind    string
		Columns map[string]*string
		Result  uint32
		nativeIPOracleState
	}
	Traces []struct {
		Used       []uint8
		Initial    nativeIPOracleState
		Operations []struct {
			Kind    string
			Slot    uint8
			IP      string
			Relay   int
			Enabled bool
			Result  uint32
			nativeIPOracleState
		}
	}
}

func readNativeIPOracle(t *testing.T) nativeIPOracle {
	t.Helper()
	b, err := os.ReadFile("../../docs/native-ip-projection-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var oracle nativeIPOracle
	if err := json.Unmarshal(b, &oracle); err != nil || len(oracle.Rows) != 160 || len(oracle.Traces) != 4 {
		t.Fatal("missing original IP records/allocator cases", err)
	}
	ops := 0
	for _, trace := range oracle.Traces {
		ops += len(trace.Operations)
	}
	if ops != 171 {
		t.Fatal("missing original allocator wrap/status/modify cases", ops)
	}
	return oracle
}

func compareNativeIPOracleState(t *testing.T, cfg Config, expected nativeIPOracleState) {
	t.Helper()
	table, err := nativeIPChecksumTable(cfg.MulticastGroups)
	if err != nil {
		t.Fatal(err)
	}
	wantSlots := map[uint8]bool{}
	for _, row := range expected.Active {
		record, err := hex.DecodeString(row.Record)
		if err != nil || len(record) != 28 || !bytes.Equal(table[row.Slot][4:], record) {
			t.Fatal("complete original IP record differs", row, table[row.Slot], err)
		}
		wantSlots[row.Slot] = true
	}
	for i, r := range table {
		if (r[0] != 0) != wantSlots[uint8(i)] {
			t.Fatal("native IP occupancy differs", i)
		}
	}
	if cfg.NativeIPAllocator == nil || cfg.NativeIPAllocator.Unknown || !slices.Equal(cfg.NativeIPAllocator.Free, expected.Free) {
		t.Fatal("original FIFO order differs", cfg.NativeIPAllocator, expected.Free)
	}
	if err := validateNativeIPState(cfg); err != nil {
		t.Fatal(err)
	}
	db := cweng.V4ChecksumDatabase{Capability43: true, IPs: table}
	sum := db.Checksum()
	if hex.EncodeToString(sum[:]) != expected.MD5 {
		t.Fatal("typed IP table differs from original registered MD5", expected.MD5, hex.EncodeToString(sum[:]))
	}
	// The original collector orders enabled entries by slot, preserves the
	// address family and copies the entire relay byte to its outgoing rows.
	wantWire := []byte{0, 0, 0, byte(len(expected.Collected))}
	for _, encoded := range expected.Collected {
		r, err := hex.DecodeString(encoded)
		if err != nil || len(r) != 28 {
			t.Fatal("bad original collected IP entry")
		}
		wantWire = append(wantWire, r[24], r[4])
		n := 4
		if r[4] == 2 {
			n = 16
		}
		wantWire = append(wantWire, r[8:8+n]...)
	}
	if got := multicastGroupValue(cfg.MulticastGroups); !bytes.Equal(got, wantWire) {
		t.Fatalf("original collector's order/family/relay differs: got %x want %x", got, wantWire)
	}
}

func TestNativeIPRestoreRecordsAndMD5MatchOriginalInstructions(t *testing.T) {
	oracle := readNativeIPOracle(t)
	matched, rejected, excluded := 0, 0, 0
	for _, row := range oracle.Rows {
		r, err := convertVendorMulticast(radioVendorRow(row.Columns))
		if row.Kind == "address_edge" && len(row.Active) == 1 {
			b, _ := hex.DecodeString(row.Active[0].Record)
			if b[4] == 0 {
				// Native SQL accepts a failed address conversion; Go's existing
				// product validation does not publish invalid multicast rows.
				if err == nil {
					t.Fatal("failed native address conversion silently became IPv4", row)
				}
				excluded++
				continue
			}
		}
		if row.Result != 0 {
			if err == nil {
				t.Fatal("native SQL NULL/ID failure silently restored", row)
			}
			rejected++
			continue
		}
		if err != nil {
			t.Fatal(row, err)
		}
		cfg := Config{MulticastGroups: []MulticastGroup{r}}
		if err := restoreNativeIPState(&cfg); err != nil {
			t.Fatal(err)
		}
		compareNativeIPOracleState(t, cfg, row.nativeIPOracleState)
		matched++
	}
	if matched != 151 || rejected != 7 || excluded != 2 {
		t.Fatal("wrong direct native IP comparison scope", matched, rejected, excluded)
	}
}

func TestNativeIPAllocatorDeleteAddAndRebuildMatchOriginalInstructions(t *testing.T) {
	oracle := readNativeIPOracle(t)
	for _, trace := range oracle.Traces {
		cfg := Config{}
		for _, slot := range trace.Used {
			r, err := newNativeIPRow(MulticastGroup{IP: fmt.Sprintf("239.2.0.%d", slot+1), Relay: slot%2 == 1, Enabled: true}, slot)
			if err != nil {
				t.Fatal(err)
			}
			cfg.MulticastGroups = append(cfg.MulticastGroups, r)
		}
		if err := restoreNativeIPState(&cfg); err != nil {
			t.Fatal(err)
		}
		for i, row := range cfg.MulticastGroups {
			slot, _ := nativeIPSlot(row)
			for _, source := range trace.Initial.Active {
				if source.Slot == slot {
					raw, err := hex.DecodeString(source.Record)
					if err != nil || len(raw) != 28 {
						t.Fatal("bad initial native IP source")
					}
					cfg.MulticastGroups[i].NativeIP = &NativeIPState{Record: [28]byte(raw)}
				}
			}
		}
		compareNativeIPOracleState(t, cfg, trace.Initial)
		for _, op := range trace.Operations {
			if op.Kind == "rebuild" {
				if err := restoreNativeIPState(&cfg); err != nil {
					t.Fatal(err)
				}
			} else {
				rows := slices.Clone(cfg.MulticastGroups)
				if op.Kind == "delete" {
					rows = slices.DeleteFunc(rows, func(r MulticastGroup) bool { id, _ := nativeIPSlot(r); return id == op.Slot })
				} else if op.Kind == "add" {
					rows = append(rows, MulticastGroup{IP: op.IP, Relay: op.Relay == 1, Enabled: op.Enabled})
				} else {
					for i, row := range rows {
						if id, _ := nativeIPSlot(row); id == op.Slot {
							rows[i].Enabled = op.Enabled
							if strings.HasPrefix(op.Kind, "modify") {
								rows[i].IP, rows[i].Relay = op.IP, op.Relay == 1
							}
						}
					}
				}
				before, _ := json.Marshal(cfg)
				err := planNativeIPUpdate(&cfg, rows)
				if op.Result == ^uint32(0) {
					after, _ := json.Marshal(cfg)
					if err == nil || !bytes.Equal(before, after) {
						t.Fatal("full native table accepted another row or changed state", op, err)
					}
				} else if err != nil {
					t.Fatal(op, err)
				}
			}
			compareNativeIPOracleState(t, cfg, op.nativeIPOracleState)
		}
	}
}

func TestNativeIPHTTPPreservesIdentityAndRestartRebuildsQueue(t *testing.T) {
	m, e := testController(t)
	rows := []MulticastGroup{{IP: "239.1.1.1", Enabled: true}, {IP: "ff02::1", Enabled: true}}
	if w := callManagement(t, m, "POST", "multicast-groups", rows); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	first, _ := nativeIPSlot(m.config.MulticastGroups[0])
	// A request omitting metadata still edits the same address's enable bit.
	rows = []MulticastGroup{{IP: "ff02::1", Enabled: true}, {IP: "239.1.1.1", Enabled: false, Relay: true}}
	if w := callManagement(t, m, "POST", "multicast-groups", rows); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if slot, _ := nativeIPSlot(m.config.MulticastGroups[1]); slot != first {
		t.Fatal("editing/reordering changed native identity")
	}
	rows = m.snapshot().MulticastGroups
	rows[1].IP = "239.1.1.2" // Explicit native identity makes this a modify.
	if w := callManagement(t, m, "POST", "multicast-groups", rows); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if slot, _ := nativeIPSlot(m.config.MulticastGroups[1]); slot != first {
		t.Fatal("explicit edit allocated a new native ID")
	}
	if w := callManagement(t, m, "POST", "multicast-groups", []MulticastGroup{{IP: "ff02::1", Enabled: true}}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := m.config.NativeIPAllocator.Free; got[len(got)-1] != first {
		t.Fatal("delete did not append the ID to the FIFO", got)
	}
	before := m.snapshot()
	expected := before
	if err := restoreNativeIPState(&expected); err != nil {
		t.Fatal(err)
	}
	backup := ConfigurationBackup{Format: "go-ac-configuration", Schema: 1, Config: before}
	if w := callManagement(t, m, "POST", "restore", backup); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if !reflect.DeepEqual(m.config.NativeIPAllocator, expected.NativeIPAllocator) || !reflect.DeepEqual(m.config.MulticastGroups, before.MulticastGroups) {
		t.Fatal("HTTP restore replayed live FIFO history or changed IP payloads")
	}
	restarted, err := New(e, cweng.NewClientTable(), filepath.Dir(m.path))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restarted.config.NativeIPAllocator, expected.NativeIPAllocator) || reflect.DeepEqual(restarted.config.NativeIPAllocator, before.NativeIPAllocator) {
		t.Fatal("startup replayed the live FIFO instead of rebuilding native cost/fix")
	}
	if !reflect.DeepEqual(restarted.config.MulticastGroups, before.MulticastGroups) {
		t.Fatal("startup changed occupied IP payloads")
	}
}

func TestNativeIPUnknownHistoryAndValidationDoNotInventSlots(t *testing.T) {
	cfg := Config{MulticastGroups: []MulticastGroup{{IP: "239.1.1.1", Enabled: true}}}
	if err := restoreNativeIPState(&cfg); err != nil || !cfg.NativeIPAllocator.Unknown {
		t.Fatal("legacy rows claimed native allocator history", cfg.NativeIPAllocator, err)
	}
	if _, err := nativeIPChecksumTable(cfg.MulticastGroups); err == nil {
		t.Fatal("legacy row produced a fabricated native checksum record")
	}
	if err := planNativeIPUpdate(&cfg, nil); err != nil || !cfg.NativeIPAllocator.Unknown {
		t.Fatal("clearing legacy rows fabricated the live FIFO", err)
	}
	if err := planNativeIPUpdate(&cfg, []MulticastGroup{{IP: "239.1.1.2", Enabled: true}}); err != nil || cfg.MulticastGroups[0].NativeIP != nil {
		t.Fatal("a later edit guessed IDs from an unknown live allocator", err)
	}
	known, _ := newNativeIPRow(MulticastGroup{IP: "239.1.1.1", Enabled: true}, 3)
	cfg = Config{MulticastGroups: []MulticastGroup{known}}
	if err := restoreNativeIPState(&cfg); err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.NativeIPAllocator = &NativeIPAllocator{Free: append(slices.Clone(cfg.NativeIPAllocator.Free), 3)}
	if validateNativeIPState(bad) == nil {
		t.Fatal("occupied slot also accepted as free")
	}
	bad = cfg
	duplicate := known
	duplicate.IP = "239.1.1.2"
	bad.MulticastGroups = []MulticastGroup{known, duplicate}
	if validateNativeIPState(bad) == nil || restoreNativeIPState(&bad) == nil {
		t.Fatal("duplicate native IDs accepted")
	}
}

func TestNativeIPFailedManagementSaveRetainsFIFOAndRecords(t *testing.T) {
	m, _ := testController(t)
	if w := callManagement(t, m, "POST", "multicast-groups", []MulticastGroup{{IP: "239.1.1.1", Enabled: true}}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	before, _ := json.Marshal(m.config)
	m.path = filepath.Join(t.TempDir(), "missing", "controller.json")
	if w := callManagement(t, m, "POST", "multicast-groups", []MulticastGroup{{IP: "239.1.1.2", Enabled: true}}); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := json.Marshal(m.config)
	if !bytes.Equal(before, after) {
		t.Fatal("failed save consumed an ID or changed an occupied record")
	}
}
