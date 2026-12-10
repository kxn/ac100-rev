package eventlog

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestNormalLevelPreservesFailuresAndRoamingEvidence(t *testing.T) {
	w := &memoryOutput{}
	l := newLog(w)
	if err := l.SetLevel("normal"); err != nil {
		t.Fatal(err)
	}
	l.Event("roaming.candidate_input", "data", func() {}) // Filter before JSON encoding.
	l.Event("client.admission", "result_code", uint32(0))
	l.Event("command.completed", "outcome", "sent")
	l.Event("client.native_snapshot", "error", "")
	l.Event("client.transition", "transition", "roamed")
	l.Event("roaming.result_created", "job_id", 12)
	l.Context(With(context.Background(), "command_id", 4), "command.completed", "outcome", "failed", "error", "timeout")
	l.Event("client.native_snapshot", "error", "timeout")
	l.Event("client.admission", "result_code", uint32(27))
	l.Event("pmk.lookup", "result", uint32(1))
	if err := l.SetLevel("invalid"); err == nil || l.Level() != "normal" {
		t.Fatal("invalid update changed level")
	}
	if err := l.SetLevel("debug"); err != nil {
		t.Fatal(err)
	}
	l.Event("roaming.candidate_input", "decision_id", 11)
	l.Close()
	if l.Stats().Filtered != 4 || l.Stats().Dropped != 0 {
		t.Fatal(l.Stats())
	}
	var candidates, failed, snapshots, roams, admissions, pmks int
	for _, line := range bytes.Split(bytes.TrimSpace(w.Bytes()), []byte{'\n'}) {
		var r map[string]any
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		switch r["event"] {
		case "roaming.candidate_input":
			candidates++
		case "command.completed":
			failed++
			if r["command_id"] != float64(4) {
				t.Fatal("context lost", r)
			}
		case "client.native_snapshot":
			snapshots++
		case "client.transition":
			roams++
		case "client.admission":
			admissions++
		case "pmk.lookup":
			pmks++
		}
	}
	if candidates != 1 || failed != 1 || snapshots != 1 || roams != 1 || admissions != 1 || pmks != 1 {
		t.Fatal(candidates, failed, snapshots, roams, admissions, pmks)
	}
}
