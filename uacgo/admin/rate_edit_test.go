package admin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestRateEditProjectionMatchesOriginalJCSAndSetters(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-rate-edit-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Policy RatePolicy
			Record string `json:"native_rate_record"`
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 16 {
		t.Fatal("missing original rate edit evidence", err)
	}
	for _, row := range evidence.Rows {
		got := nativeRateChecksum(row.Policy)
		if hex.EncodeToString(got[:]) != row.Record {
			t.Fatal("rate DB edit projection differs from original JCS/setters", row.Policy, got, row.Record)
		}
	}
}

func TestRateDatabaseChangesNeverSendOrArmChecksumRetry(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	p := defaultRatePolicy()
	p.G.Basic, p.G.Supported = []float64{12}, []float64{24, 54}
	cfg.Rates = &p
	m.mu.Lock()
	m.config = cfg
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	m.observeRateDatabase(context.Background(), ap)
	m.mu.Lock()
	st := m.status[ap.ID+"/rates"]
	m.mu.Unlock()
	if st.State != "saved" {
		t.Fatal("local DB write pretended to have an AP receipt", st)
	}
	// Advancing the old retry age must never create a packet or timer.
	st.At = time.Now().Add(-24 * time.Hour)
	m.mu.Lock()
	m.status[ap.ID+"/rates"] = st
	m.mu.Unlock()
	for range 3 {
		m.observeRateDatabase(context.Background(), ap)
	}
	m.mu.Lock()
	m.config.Rates = nil
	m.mu.Unlock()
	m.observeRateDatabase(context.Background(), ap)
	m.mu.Lock()
	dirty := m.batchRevision[ap.ID] != revision || m.hasChecksumRequestLocked(ap) || m.checksumTimers[ap.ID] != nil
	restored := m.applied[ap.ID+"/rates"] == configurationKey(effectiveRatePolicy(m.config, ap), ap.ConnectedAt) && m.status[ap.ID+"/rates"].State == "saved"
	m.mu.Unlock()
	if dirty {
		t.Fatal("rate DB edit manufactured checksum delivery")
	}
	if !restored {
		t.Fatal("removal did not restore the local default rate DB")
	}
	checksumReceiptBarrier(t, m, ap)
	if got := sendTimingEvents(f); len(got) != 0 {
		t.Fatal("rate DB write emitted AP commands", got)
	}
}

func TestRateEditWhileRFPendingKeepsProducerAndFutureRFUsesNewDB(t *testing.T) {
	m, f, ap, cfg := ordinaryRFFixture(t)
	// Enter through the real management boundary before the RF event. This
	// fixture otherwise contains raw rows without persisted AP defaults.
	m.mu.Lock()
	err := m.saveManagement(m.config)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	entered, _ := holdInterleaveACK(t, f)
	ctx := context.Background()
	before := m.snapshot()
	m.reconcileRadio(ctx, ap, before.Radios[0], before)
	first := waitMasterRFPacket(t, entered)
	m.mu.Lock()
	generation, revision := m.configurationGeneration, m.batchRevision[ap.ID]
	flight := m.radioFlights[radioSlot{ap.ID, 1}]
	next := m.config
	p := defaultRatePolicy()
	p.G.Basic, p.G.Supported = []float64{12}, []float64{24, 54}
	next.Rates = &p
	err = m.saveManagement(next)
	invalidated := m.configurationGeneration != generation || m.batchRevision[ap.ID] != revision
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if invalidated {
		t.Fatal("rate-only DB save invalidated an accepted RF event")
	}
	after := m.snapshot()
	m.reconcileRadio(ctx, ap, after.Radios[0], after)
	m.observeRateDatabase(ctx, ap)
	m.mu.Lock()
	replaced := m.radioFlights[radioSlot{ap.ID, 1}] != flight
	m.mu.Unlock()
	if replaced {
		t.Fatal("rate-only edit replaced accepted RF work")
	}
	releaseRFResult(t, f, first, 0)
	waitRadioSubmission(t, m, ap, 1)
	checksumReceiptBarrier(t, m, ap)
	if got := rrmRFOperations(f); !reflect.DeepEqual(got, [][2]uint8{{1, 2}, {1, 1}}) {
		t.Fatal("rate edit duplicated an in-flight RF producer", got)
	}
	// A real subsequent RF edit must read the new rate DB in its ON packet.
	m.mu.Lock()
	next = m.config
	next.Radios = append([]RadioSetting(nil), next.Radios...)
	r := cloneRadio(cfg.Radios[0])
	channel := 6
	r.Channel = &channel
	next.Radios[0] = r
	err = m.saveManagement(next)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	after = m.snapshot()
	m.reconcileRadio(ctx, ap, after.Radios[0], after)
	waitRadioSubmission(t, m, ap, 1)
	m.observeRateDatabase(ctx, ap)
	checksumReceiptBarrier(t, m, ap)
	f.mu.Lock()
	defer f.mu.Unlock()
	var rates [][]byte
	for _, packet := range f.packets {
		for _, el := range packet.Elements {
			if el.Type == 0x25 && len(el.Value) >= 10 && binary.BigEndian.Uint16(el.Value[6:]) == 0xa {
				rates = append(rates, el.Value[10:])
			}
		}
	}
	if len(rates) != 2 || !bytes.Equal(rates[1], legacyRadioRateValue(effectiveRatePolicy(after, ap), ap, 1)) {
		t.Fatal("future RF missed new rate DB or independent rate packet reappeared", rates)
	}
}

func TestRateDatabaseObserverCannotPublishForRevokedMaster(t *testing.T) {
	m, _, ap, cfg := ordinaryRFFixture(t)
	m.mu.Lock()
	p := defaultRatePolicy()
	cfg.Rates = &p
	m.config = cfg
	m.mu.Unlock()
	ctx, _, _ := m.masterPolicyContext(context.Background(), ap)
	m.masterTimeSyncNeeded(ap)
	m.observeRateDatabase(ctx, ap)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.applied[ap.ID+"/rates"] != "" {
		t.Fatal("revoked master published rate DB state")
	}
}
