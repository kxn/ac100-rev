package cweng

import "testing"

func TestClientTableImplicitLeaveOnRoam(t *testing.T) {
	table := NewClientTable()
	var got []ClientTransition
	table.OnImplicitLeave = func(tr ClientTransition) { got = append(got, tr) }
	mac := [6]byte{0x02, 0, 0, 0, 0, 1}
	table.StationEvent(ClientEvent{Kind: "associate", MAC: mac, APID: "ap-a", RadioID: 1, WLANID: 1})
	table.StationEvent(ClientEvent{Kind: "associate", MAC: mac, APID: "ap-b", RadioID: 2, WLANID: 1})
	if len(got) != 1 {
		t.Fatalf("implicit leave calls = %d, want 1", len(got))
	}
	if got[0].FromAP != "ap-a" || got[0].FromRadio != 1 || got[0].MAC != mac {
		t.Fatalf("implicit leave = %+v", got[0])
	}
	// Re-associating at the same position must not emit another delete.
	table.StationEvent(ClientEvent{Kind: "associate", MAC: mac, APID: "ap-b", RadioID: 2, WLANID: 1})
	if len(got) != 1 {
		t.Fatalf("same-position implicit leave calls = %d, want 1", len(got))
	}
	// A radio move on the same AP must delete the stale station entry on the
	// old radio; the vendor callback keys on AP+radio, not AP alone.
	table.StationEvent(ClientEvent{Kind: "associate", MAC: mac, APID: "ap-b", RadioID: 1, WLANID: 1})
	if len(got) != 2 {
		t.Fatalf("same-AP radio implicit leave calls = %d, want 2", len(got))
	}
	if got[1].FromAP != "ap-b" || got[1].FromRadio != 2 || got[1].Radio != 1 {
		t.Fatalf("same-AP implicit leave = %+v", got[1])
	}
}
