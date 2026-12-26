package capwap

import (
	"bytes"
	"testing"
)

func TestPrivVapInfoListRoundTripPreservesMACFlagsAndDetail(t *testing.T) {
	list := PrivVapInfoList{
		{MAC: [6]byte{2, 0, 0, 0, 0, 1}, RadioID: 1, WLANID: 2, Field: 7, Flags: 0x40},
		{MAC: [6]byte{2, 0, 0, 0, 0, 2}, RadioID: 2, WLANID: 3, Field: 0, Flags: 0x80, DetailTag: 1, DetailID: 9, Detail: []byte{0xaa, 0xbb}},
	}
	raw := list.AssembleValue()
	got, err := ParsePrivVapInfoList(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].MAC != list[0].MAC || got[0].Flags != 0x40 || got[0].RadioID != 1 || got[0].WLANID != 2 {
		t.Fatal("first entry lost", got)
	}
	if got[1].MAC != list[1].MAC || got[1].Flags != 0x80 || got[1].DetailID != 9 || !bytes.Equal(got[1].Detail, []byte{0xaa, 0xbb}) {
		t.Fatal("detail entry lost", got)
	}
	if _, err := ParsePrivVapInfoList(raw[:len(raw)-1]); err == nil {
		t.Fatal("truncated detail accepted")
	}
}
