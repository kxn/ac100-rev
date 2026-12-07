package cweng

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"uacgo/capwap"
)

func learningRequest(t *testing.T, firmware byte) (*capwap.ParsedPacket, []byte) {
	t.Helper()
	b, err := os.ReadFile("../testdata/v6-apdb-tl7ap5100.bin")
	if err != nil {
		t.Fatal(err)
	}
	// The format is shared by V4/V6; keep this report in V4's supported flags.
	req, _ := capwap.NewParsedPacket(1)
	req.Elements = []capwap.Element{vendorElement(0x51, b), vendorElement(0x5b, append([]byte{firmware}, make([]byte, 15)...))}
	return req, b
}
func TestAPDBLearningSurvivesRestartAndUsesFirmwareHardwareKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "apdb.json")
	if err := os.WriteFile(path, []byte(`{"vendor":0,"ap_list":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	req, b := learningRequest(t, 1)
	table, control := linkageTableFixture()
	req.Elements = append(req.Elements, vendorElement(0x7f, table), vendorElement(0x90, control))
	if err = db.learnPacket(req, b); err != nil {
		t.Fatal(err)
	}
	id := binary.BigEndian.Uint32(b[4:])
	second := append([]byte(nil), b...)
	// Mandatory radio data is untouched; different firmware names make the
	// selected variant externally visible after loading the persisted cache.
	nameStart := 18
	second[nameStart] = 'X'
	req2, _ := learningRequest(t, 2)
	if err = db.learnPacket(req2, second); err != nil {
		t.Fatal(err)
	}
	restarted, err := LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ fw, name string }{{"01000000000000000000000000000000", "T"}, {"02000000000000000000000000000000", "X"}, {"unknown", "T"}} {
		ap := &APEntry{ModelID: id, HardwareVersion: "1.0", FirmwareID: tc.fw}
		restarted.ResolveCapabilities(ap)
		if len(ap.Capabilities) != 2 || ap.Model[:1] != tc.name || ap.Capabilities[0].Source != "negotiated-ap-report" {
			t.Fatal("wrong learned variant", tc, ap)
		}
		if tc.name == "T" && (ap.RadioLinkage == nil || ap.RadioLinkage.TableID != 1 || len(ap.RadioLinkage.Rows) != 1) {
			t.Fatal("negotiated RRST missing after restart", ap.RadioLinkage)
		}
	}
	incompatible := &APEntry{ModelID: id, HardwareVersion: "2.0", FirmwareID: "01000000000000000000000000000000"}
	restarted.ResolveCapabilities(incompatible)
	if len(incompatible.Capabilities) != 0 {
		t.Fatal("learned cache crossed hardware revisions")
	}
}
func TestAPDBNegotiationGatesAndFirstPrivateElement(t *testing.T) {
	e, s, _ := requestTestSession(t)
	db := &APDB{}
	e.UseAPDB(db)
	e.RegisterApdbHandlers(e)
	req, b := learningRequest(t, 1)
	req.Control.MsgType = 3
	for _, tc := range []struct {
		name   string
		change func([]byte)
	}{
		{"version", func(b []byte) { b[0] = 2 }},
		{"vendor", func(b []byte) { b[1] = 3 }},
		{"unsupported_flags", func(b []byte) { b[8] = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := append([]byte(nil), b...)
			tc.change(bad)
			req.Elements = append([]capwap.Element{vendorElement(0x51, bad), vendorElement(0x51, b)}, req.Elements[1:]...)
			rsp, _ := capwap.NewParsedPacket(4)
			e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
			if successfulResponse(rsp) || len(db.reportedModels) != 0 {
				t.Fatal("invalid first report learned a later valid record")
			}
		})
	}
	req.Elements = []capwap.Element{vendorElement(0x51, b)}
	rsp, _ := capwap.NewParsedPacket(4)
	setStationResult(rsp, 9)
	e.reg.handleMsg(&Ctx{Session: s}, 3, req, rsp)
	if len(db.reportedModels) != 0 {
		t.Fatal("failed Join changed negotiation DB")
	}
}
func TestAPDBHashOriginalInstructionVectors(t *testing.T) {
	// Executed from V4 uac_hash_update@5194d4 by audit_v4_pure_functions.py.
	for _, v := range []struct {
		data       string
		seed, want uint32
	}{
		{"", 0, 0}, {"a", 0, 0x62}, {"abc", 0, 0x636264},
		{"abcd", 0, 0xb8142fa3}, {"abcde", 0, 0xbbda7196},
		{"TL-XAP3007GC-PoE/DC", 0x12345678, 0x4175779e},
		{"\x00\x01\x00\x00", 12345, 0x83aa66b4},
	} {
		if got := apdbHash([]byte(v.data), v.seed); got != v.want {
			t.Fatalf("%q: got%x want%x", v.data, got, v.want)
		}
	}
}
