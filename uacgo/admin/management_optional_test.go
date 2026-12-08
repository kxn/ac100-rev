package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestManagementOptionalBaseMatchesOriginalOrderAndBluetoothWord(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-management-optional-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Base []struct {
			Account  bool `json:"account_capability"`
			Elements []struct {
				Type, Kind uint16
				Value      string
			}
		}
	}
	if err := json.Unmarshal(b, &evidence); err != nil || len(evidence.Base) != 2 {
		t.Fatal(err)
	}
	on := true
	echo, keep, miss, idle, vlan := uint8(19), uint32(30), uint32(9), uint32(3600), uint16(100)
	for _, row := range evidence.Base {
		ap := cweng.APStatus{ExtWirePhys: 1, SupportTrunk: true, GeneralCapabilities: []uint32{1 << 12, 1 << 10, 1<<9 | 1<<13}}
		if row.Account {
			ap.GeneralCapabilities[2] |= 1 << 15
		}
		o := APOptions{EchoSeconds: &echo, ClientKeepAlive: &keep, EchoMisses: &miss, ClientIdle: &idle, OfflineSelfManage: &on, Ports: []APPort{{ID: 1, VLAN: &vlan}}, Trunk: &on, LEDWiFiSync: &on, Bluetooth: &on, FitFatButton: &on, Account: &APAccount{Username: "audit-user", Password: "audit-password"}}
		els, err := managementElements(o, ap)
		if err != nil || len(els) != len(row.Elements) {
			t.Fatal(els, row.Elements, err)
		}
		for i, want := range row.Elements {
			value, kind := els[i].Value, els[i].Type
			if els[i].Type == 0x25 {
				kind = capwap.Uint16BE(value[6:8])
				value = value[10:]
			}
			if els[i].Type != want.Type || kind != want.Kind || hex.EncodeToString(value) != want.Value {
				t.Fatal("native optional element order/value differs", i, els[i], want)
			}
		}
		bluetooth := "1"
		imported, err := vendorAPOptions(radioVendorRow(map[string]*string{"bluetooth_enable": &bluetooth}))
		if err != nil || imported.Bluetooth == nil || !*imported.Bluetooth {
			t.Fatal("backup dropped Bluetooth", imported, err)
		}
		copy := cloneOptions(imported)
		*copy.Bluetooth = false
		if !*imported.Bluetooth {
			t.Fatal("Bluetooth configuration borrowed pointer")
		}
	}
}

func TestUSBIndependentMasterSubmissionAndLateRejection(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25, 0, 0, 1 << 4}
	on := true
	cfg.APDefaults.USB = &on
	m.mu.Lock()
	m.config, m.known[ap.ID] = cfg, ap
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	m.applyUSB(context.Background(), ap)
	first := waitMasterRFPacket(t, entered)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	flight := m.runtimeControls[ap.ID+"/ap-settings"]
	pending := flight.Pending
	m.mu.Unlock()
	if !flight.Submitted || pending < 2 {
		t.Fatal("USB ACK blocked management", flight)
	}
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	f.mu.Lock()
	packets := append([]*capwap.ParsedPacket(nil), f.packets...)
	f.mu.Unlock()
	if len(packets) < 2 || len(packets[0].Elements) != 1 {
		t.Fatal("USB not an independent request", packets)
	}
	for _, packet := range packets {
		usb, base := false, false
		for _, el := range packet.Elements {
			if el.Type == 0x25 {
				_, a := privateEnvelopeValue(el.Value, 0xd7)
				_, b := privateEnvelopeValue(el.Value, 5)
				usb = usb || a
				base = base || b
			}
		}
		if usb && base {
			t.Fatal("USB shared base packet")
		}
	}
	m.mu.Lock()
	state := m.status[ap.ID+"/usb"]
	m.mu.Unlock()
	if state.State != "rejected" {
		t.Fatal("lost late USB rejection", state)
	}
	before := sendTimingEvents(f)
	m.applyUSB(context.Background(), ap)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	if !reflect.DeepEqual(before, sendTimingEvents(f)) {
		t.Fatal("poll replayed consumed USB failure")
	}
}

func TestUSBEditDoesNotInvalidateOtherMasterProducers(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25, 0, 0, 1 << 4}
	off, on := false, true
	cfg.APDefaults.USB = &off
	m.mu.Lock()
	m.config, m.known[ap.ID] = cfg, ap
	m.mu.Unlock()
	m.applyUSB(context.Background(), ap)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	before := len(sendTimingEvents(f))
	m.mu.Lock()
	revision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	next := m.snapshot()
	next.APDefaults.USB = &on
	next.Version++
	if configurationDispatchKey(cfg) != configurationDispatchKey(next) {
		t.Fatal("USB edit revoked other producer generations")
	}
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementAPEvent)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m.applyUSB(context.Background(), ap)
	if err := m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	afterRevision := m.batchRevision[ap.ID]
	m.mu.Unlock()
	if afterRevision != revision {
		t.Fatal("USB edit dirtied unrelated RF/WLAN checksum", revision, afterRevision)
	}
	if got := sendTimingEvents(f)[before:]; !reflect.DeepEqual(got, []uint16{0xd7}) {
		t.Fatal("USB live edit replayed other master packets", got)
	}
	values := privateValues(f, 0xd7)
	if len(values) != 2 || hex.EncodeToString(values[1]) != "00010002000101" {
		t.Fatal("USB native TLV differs", values)
	}
}
