package cweng

import (
	"encoding/json"
	"os"
	"testing"
)

func TestFSMGatesAgainstOriginalInstructions(t *testing.T) {
	raw, err := os.ReadFile("../testdata/v4-fsm-gates.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []struct {
			State, Event int
			Image        bool   `json:"image_transfer"`
			Kind         uint32 `json:"message_type"`
			Accepted     bool
			Routine      string
		}
	}
	if err = json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors.Cases {
		s := &Session{State: uint32(v.State), imageTransfer: v.Image}
		// Gate checks are pure: no timers, sockets, callbacks or AP inventory.
		got := s.processEvent(&Event{ID: uint32(v.Event), MsgType: v.Kind}) == nil
		if got != v.Accepted {
			t.Errorf("%s image=%v msg=%x: Go accepted=%v original=%v", v.Routine, v.Image, v.Kind, got, v.Accepted)
		}
	}
}
