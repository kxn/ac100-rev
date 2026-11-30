package capwap

import "testing"

func TestParsePrivPassthrough(t *testing.T) {
	wire := []byte{1, 2, 3, 4, 0, 0, 0, 9, 0, 0, 0, 3, 'a', 'b', 'c'}
	v, err := ParsePrivPassthrough(wire)
	if err != nil || v.Value != 9 || string(v.Data) != "abc" || v.Header[2] != 3 {
		t.Fatal(v, err)
	}
	for _, bad := range [][]byte{wire[:8], wire[:14], append(append([]byte{}, wire...), 0)} {
		if _, err := ParsePrivPassthrough(bad); err == nil {
			t.Fatalf("accepted %x", bad)
		}
	}
}
