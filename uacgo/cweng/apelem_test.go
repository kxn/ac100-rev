package cweng

import (
	"encoding/binary"
	"testing"

	"uacgo/capwap"
)

func TestSSIDMLOJoinUpdateRespectsNativeEarlyReturnBlocks(t *testing.T) {
	for caps := 0; caps < 4; caps++ {
		for blocks := 0; blocks < 4; blocks++ {
			p, _ := capwap.NewParsedPacket(3)
			general := make([]byte, 16)
			if caps&1 != 0 {
				binary.BigEndian.PutUint32(general[8:], 1<<19) // cap83
			}
			if caps&2 != 0 {
				binary.BigEndian.PutUint32(general[4:], 1<<27) // cap59
			}
			p.Elements = []capwap.Element{{Type: 0x32, Value: general}, vendorElement(0x8f, []byte{0, 1, 0, 95, 0, 4, 0, 0, 0, 2})}
			if blocks&1 != 0 {
				p.Elements = append(p.Elements, vendorElement(0xb5, []byte{0}))
			}
			if blocks&2 != 0 {
				p.Elements = append(p.Elements, vendorElement(0x90, []byte{0}))
			}
			ap, err := ParseAPEntry(p)
			if err != nil {
				t.Fatal(err)
			}
			want := (caps&1 == 0 || blocks&1 != 0) && (caps&2 == 0 || blocks&2 != 0)
			if ap.SSIDMLOJoinUpdate() != want {
				t.Fatal("Join tail gate differs", caps, blocks, ap.SubCapabilities)
			}
		}
	}
}

// Parse the vendor cw_join_req fixture: the AP's identity elements must come
// out with the values encoded in the vendor template
// (name "My WTP 1", location "Next to Fridge", local ip 192.168.1.200).
func TestParseAPEntryFromFixture(t *testing.T) {
	raw := mustFixture(t, "cw_join_req_0074f150.bin")
	pkt, err := capwap.ParsePacket(raw)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := ParseAPEntry(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if ap.Name != "My WTP 1" {
		t.Fatalf("name = %q", ap.Name)
	}
	if ap.Location != "  Next to Fridge" { // fixture keeps two leading spaces
		t.Fatalf("location = %q", ap.Location)
	}
	if ap.LocalIP != [4]byte{192, 168, 1, 200} {
		t.Fatalf("local ip = %v", ap.LocalIP)
	}
	if ap.RadioCount != 2 {
		t.Fatalf("radio count = %d", ap.RadioCount)
	}
	if ap.Serial == "" {
		t.Fatal("serial missing (board data sub-element 1)")
	}
	t.Logf("model=%d serial=%s", ap.ModelID, ap.Serial)
}

func TestParseAPEntryReadsPrivateVapInfoListAndMapsParent(t *testing.T) {
	list := capwap.PrivVapInfoList{{MAC: [6]byte{2, 1, 2, 3, 4, 5}, RadioID: 1, WLANID: 2, Flags: 0x40}}
	p, _ := capwap.NewParsedPacket(3)
	p.Elements = []capwap.Element{{Type: 0x008c, Value: list.AssembleValue()}}
	entry, err := ParseAPEntry(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(entry.VapInfoList) != 1 || entry.VapInfoList[0].MAC != list[0].MAC || entry.VapInfoList[0].Flags&0x40 == 0 {
		t.Fatal("private 0x8c not retained on APEntry", entry.VapInfoList)
	}
	entry.VapParent = "parent-id"
	s := &Session{apEntry: entry}
	status := s.statusLocked()
	if status.VapParent != "parent-id" || !status.MeshPAPKnown || status.MeshPAP != "parent-id" {
		t.Fatal("0x8c parent did not map to AP physical uplink", status)
	}
}
