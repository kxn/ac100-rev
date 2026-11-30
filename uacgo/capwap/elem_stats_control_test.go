package capwap

import "testing"

func TestPrivStatisticsControlRoundtrip(t *testing.T) {
	want := PrivStatisticsControl{A: 1, B: 2, C: 3, D: 10, E: 20, F: 30}
	got, err := ParsePrivStatisticsControl(want.AssembleValue())
	if err != nil || *got != want {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, n := range []int{8, 10} {
		if _, err := ParsePrivStatisticsControl(make([]byte, n)); err == nil {
			t.Fatalf("accepted %d bytes", n)
		}
	}
}
