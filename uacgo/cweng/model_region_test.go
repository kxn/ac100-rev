package cweng

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestModelRegionLearningRetainsIndependentListAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "apdb.json")
	if err := os.WriteFile(path, []byte(`{"vendor":0,"ap_list":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	req, info := learningRequest(t, 1)
	// Native97 records have independently sized names/channel strings.
	regions := []byte{2, 7, 2, 'C', 'N', 4, '1', ',', '6', ' ', 8, 0, 0}
	req.Elements = append(req.Elements, vendorElement(0x97, regions))
	if err := db.learnPacket(req, info); err != nil {
		t.Fatal(err)
	}
	db, err = LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	ap := APStatus{ModelID: binary.BigEndian.Uint32(info[4:]), HardwareVersion: "1.0", FirmwareID: "01000000000000000000000000000000"}
	if !db.modelSupportsRegion(ap, 7) || !db.modelSupportsRegion(ap, 8) || db.modelSupportsRegion(ap, 0) {
		t.Fatal("model list lost or replaced by channel/RRST inference")
	}
	ap.FirmwareID = "unknown"
	if !db.modelSupportsRegion(ap, 7) {
		t.Fatal("default firmware binding lost")
	}
	ap.HardwareVersion = "2.0"
	if db.modelSupportsRegion(ap, 7) {
		t.Fatal("model list crossed hardware revision")
	}
	for _, invalid := range [][]byte{nil, {1}, {1, 7, 4, 'C'}, {1, 7, 0, 3, '1'}, {0, 7}} {
		if _, err := ParseAPRegions(invalid); err == nil {
			t.Fatalf("accepted malformed97: %x", invalid)
		}
	}
}

func TestModelRegionStaticAndNegotiatedHardwareLists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apdb.json")
	if err := os.WriteFile(path, []byte(`{"ap_list":[{"id":1,"models":[{"hwver":"1.0","region_list":[{"region_code":7,"region_name":"CN","region_ch_lst":"1,6"}]}]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	ap := APStatus{ModelID: 1, HardwareVersion: "1.0"}
	if !db.modelSupportsRegion(ap, 7) || db.modelSupportsRegion(ap, 0) {
		t.Fatal("static model regions not read")
	}
}
