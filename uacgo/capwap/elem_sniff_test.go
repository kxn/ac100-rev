package capwap

import "testing"

func TestParsePrivSniffingStatistics(t *testing.T) {
	wire := []byte{0, 0, 0, 1}
	row := make([]byte, 20)
	row[0], row[1] = 3, 36
	copy(row[2:8], []byte{1, 2, 3, 4, 5, 6})
	row[8] = 0xa0
	row[12], row[13], row[14], row[15] = 0, 0, 1, 2
	row[16] = 9
	wire = append(wire, row...)
	v, err := ParsePrivSniffingStatistics(wire)
	if err != nil || len(v.Rows) != 1 || v.Rows[0].Channel != 36 || v.Rows[0].Timestamp != 0x102 || v.Rows[0].Flag != 9 {
		t.Fatal(v, err)
	}
	for _, bad := range [][]byte{nil, wire[:4], wire[:20], []byte{0, 0, 1, 0xf5}} {
		if _, err := ParsePrivSniffingStatistics(bad); err == nil {
			t.Fatalf("accepted %x", bad)
		}
	}
}
