package capwap

import "testing"

func TestParsePrivTimeSync(t *testing.T) {
	v, err := ParsePrivTimeSync([]byte{0, 0, 0, 10, 0, 0, 0, 3})
	if err != nil || v.APTime != 10 || v.Threshold != 3 {
		t.Fatal(v, err)
	}
	if _, err := ParsePrivTimeSync(make([]byte, 7)); err == nil {
		t.Fatal("short 0x8d accepted")
	}
}
