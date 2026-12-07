package cweng

import (
	"encoding/binary"
	"net"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
)

func hdapJoinForTest(t *testing.T, mac string, peer, direction []byte) *capwap.ParsedPacket {
	t.Helper()
	b, err := os.ReadFile("../testdata/cw_join_req_0074f150.bin")
	if err != nil {
		t.Fatal(err)
	}
	p, err := capwap.ParsePacket(b)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := net.ParseMAC(mac)
	board := append([]byte{0, 0, 0, 0, 0, 4, 0, 6}, id...)
	for _, row := range []struct {
		kind uint16
		data []byte
	}{{7, peer}, {8, direction}} {
		if row.data == nil {
			continue
		}
		board = binary.BigEndian.AppendUint16(board, row.kind)
		board = binary.BigEndian.AppendUint16(board, uint16(len(row.data)))
		board = append(board, row.data...)
	}
	p.Elements = append(p.Elements, capwap.Element{Type: 0x26, Value: board})
	p.Control.SeqNum = 21
	return p
}

func TestHDAPJoinDirectionRejectsBeforeInventoryAndCallbacks(t *testing.T) {
	for _, tc := range []struct {
		name, mac, peer string
		direction       uint32
		valid           bool
	}{
		{"lower", "02:00:00:00:00:01", "02:00:00:00:00:03", 1, true},
		{"upper", "02:00:00:00:00:03", "02:00:00:00:00:01", 2, true},
		{"earlier-byte-decides", "02:00:00:00:01:ff", "02:00:00:00:02:00", 1, true},
		{"earlier-byte-wrong", "02:00:00:00:01:ff", "02:00:00:00:02:00", 2, false},
		{"equal", "02:00:00:00:00:01", "02:00:00:00:00:01", 1, false},
		{"wrong-side", "02:00:00:00:00:01", "02:00:00:00:00:03", 2, false},
		{"zero", "02:00:00:00:00:01", "02:00:00:00:00:03", 0, false},
		{"unknown", "02:00:00:00:00:01", "02:00:00:00:00:03", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := NewEngine(0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { e.Close() })
			inventory := &joinTestStore{}
			e.UseStore(inventory)
			e.RegisterAttachHandlers(fixtureIdentity{})
			callbacks, sends := 0, 0
			e.OnAPJoin = func(APStatus, bool) error { callbacks++; return nil }
			e.sendToForTest = func(_ *net.UDPAddr, _ []byte) error { sends++; return nil }
			peer, _ := net.ParseMAC(tc.peer)
			p := hdapJoinForTest(t, tc.mac, peer, binary.BigEndian.AppendUint32(nil, tc.direction))
			e.handlePlainDatagram(p.Assemble(), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12003})
			if tc.valid {
				aps := e.APs()
				if inventory.calls != 1 || callbacks != 1 || sends != 1 || len(aps) != 1 || !aps[0].HDAPPairReported || aps[0].HDAPPeerMAC != tc.peer || aps[0].HDAPDirection != tc.direction {
					t.Fatal("valid declaration was lost or rejected", inventory.calls, callbacks, sends, aps)
				}
			} else if inventory.calls != 0 || callbacks != 0 || sends != 0 || len(e.APs()) != 0 {
				t.Fatal("invalid direction mutated inventory or was acknowledged", inventory.calls, callbacks, sends)
			}
		})
	}
}

func TestHDAPDeclarationRequiresBothBoardFieldsAndPreservesNativePrefixes(t *testing.T) {
	peer, _ := net.ParseMAC("02:00:00:00:00:03")
	direction := []byte{0, 0, 0, 1}
	for _, tc := range []struct {
		name            string
		peer, direction []byte
		reported, bad   bool
	}{
		{"neither", nil, nil, false, false},
		{"peer-only", peer, nil, false, false},
		{"direction-only", nil, direction, false, false},
		{"both", peer, direction, true, false},
		{"extended", append(append([]byte{}, peer...), 0x99), append(append([]byte{}, direction...), 0x88), true, false},
		{"short-peer", peer[:5], direction, false, true},
		{"short-direction", peer, direction[:3], false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, err := ParseAPEntry(hdapJoinForTest(t, "02:00:00:00:00:01", tc.peer, tc.direction))
			if (err != nil) != tc.bad {
				t.Fatal("wrong declaration parsing result", err)
			}
			if tc.bad {
				return
			}
			if ap.HDAPPairReported != tc.reported || tc.reported && (ap.HDAPPeerMAC != peer.String() || ap.HDAPDirection != 1) || !tc.reported && (ap.HDAPPeerMAC != "" || ap.HDAPDirection != 0) {
				t.Fatal("incomplete declaration created a pair or prefix was changed", ap)
			}
		})
	}
}

func TestHDAPDirectionGateAlsoAppliesToForwardedJoinForms(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "public75", true: "private76"}[private], func(t *testing.T) {
			e, parent, sent := requestTestSession(t)
			parent.apEntry.MAC = "02:00:00:00:00:11"
			parent.apEntry.GeneralCapabilities = []uint32{0, 1 << 12}
			id := "02:00:00:00:00:01"
			e.RegisterMeshControl(nil, func(_ string, _ time.Time, child string, _ uint8) bool { return child == id })
			inventory := &joinTestStore{}
			e.UseStore(inventory)
			peer, _ := net.ParseMAC("02:00:00:00:00:03")
			join := hdapJoinForTest(t, id, peer, []byte{0, 0, 0, 2})
			if private {
				value, err := capwap.AssembleMeshPublic([]string{id}, join.Elements)
				if err != nil {
					t.Fatal(err)
				}
				mac, _ := net.ParseMAC(id)
				req, _ := capwap.NewParsedPacket(9)
				req.Control.SeqNum = 31
				req.Elements = []capwap.Element{meshControlElement([]capwap.VendorRecord{{Type: 4, Value: append(mac, value[10:]...)}})}
				e.handlePlainDatagram(req.Assemble(), parent.Addr)
				if len(sent) != 1 {
					t.Fatal("private Join failure did not return the parent event response")
				}
				response := <-sent
				payload, ok := firstPrivateElement(response, 0x76)
				rows, err := capwap.ParseVendorList(payload)
				if !ok || err != nil || len(rows) != 1 || rows[0].Type != 5 || len(rows[0].Value) < 6 {
					t.Fatal("missing private child failure response", rows, err)
				}
				els, err := capwap.ParseElements(rows[0].Value, 6, len(rows[0].Value)-6)
				if err != nil || successfulResponse(&capwap.ParsedPacket{Elements: els}) {
					t.Fatal("private child returned success for invalid direction", err)
				}
			} else {
				e.handlePlainDatagram(wrapMeshTest(t, id, join), parent.Addr)
				if len(sent) != 0 {
					t.Fatal("public child Join was acknowledged despite invalid direction")
				}
			}
			if inventory.calls != 0 || e.findAP(id) != nil || parent.dead || parent.State != StateRun {
				t.Fatal("invalid child mutated inventory or parent state", inventory.calls)
			}
		})
	}
}

func TestHDAPClassificationUsesModelFlagAndCurrentReport(t *testing.T) {
	db, err := LoadAPDB("../data/apdb.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   uint32
		hw   string
		want bool
	}{{402705921, "1.0", true}, {402705921, "9.0", false}, {637554177, "1.0", false}} {
		ap := &APEntry{ModelID: tc.id, HardwareVersion: tc.hw}
		db.ResolveHDAP(ap)
		if ap.HDAPModel != tc.want {
			t.Fatal("HDAP classification ignored the model flag or hardware", tc, ap.HDAPModel)
		}
	}
	for _, reported := range []byte{0, 1} {
		p := hdapJoinForTest(t, "02:00:00:00:00:01", nil, nil)
		info := make([]byte, 16)
		info[15] = 1
		info = append(info, 6, 1, reported)
		p.Elements = append(p.Elements, vendorElement(0x51, info))
		ap, err := ParseAPEntry(p)
		if err != nil {
			t.Fatal(err)
		}
		ap.ModelID, ap.HardwareVersion = 402705921, "1.0"
		db.ResolveHDAP(ap)
		if ap.HDAPModel != (reported != 0) {
			t.Fatal("static model overrode current private51 classification", reported, ap.HDAPModel)
		}
		info[len(info)-2] = 2
		if _, err := ParseAPCapabilities(info); err == nil {
			t.Fatal("invalid HDAP subtype size accepted")
		}
	}
	var base APDBModel
	for _, model := range db.APList {
		if model.ID == 402705921 {
			base = model
		}
	}
	base.HDAPModel = false
	variant := NegotiatedModel{ID: base.ID, APList: []APDBModel{base}}
	variant.FirmwareIDs = append(variant.FirmwareIDs, struct {
		FirmwareID string `json:"fwid"`
		Index      int    `json:"ap_index"`
	}{"known-firmware", 0})
	db.Negotiated = []NegotiatedModel{variant}
	ap := &APEntry{ModelID: uint32(base.ID), HardwareVersion: "1.0", FirmwareID: "known-firmware"}
	db.ResolveHDAP(ap)
	if ap.HDAPModel {
		t.Fatal("legacy static HDAP flag overrode the selected firmware variant")
	}
}
