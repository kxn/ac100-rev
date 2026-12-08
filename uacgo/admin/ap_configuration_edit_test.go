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

func TestAPConfigurationEditProducerMatchesOriginalFlag1(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-ap-config-edit-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Role        uint32
			Account     bool   `json:"account_capability"`
			WebPassword string `json:"web_password"`
			Elements    []struct {
				Type, Kind uint16
				Value      string
			}
		}
	}
	if err = json.Unmarshal(raw, &evidence); err != nil || len(evidence.Rows) != 13 {
		t.Fatal(err)
	}
	on := true
	echo, keep, miss, idle, vlan := uint8(19), uint32(30), uint32(9), uint32(3600), uint16(100)
	for _, row := range evidence.Rows {
		if row.Role == 5 {
			continue
		} // The caller suppresses the whole role5 producer.
		ap := cweng.APStatus{ExtWirePhys: 1, SupportTrunk: true, GeneralCapabilities: []uint32{1 << 12, 1 << 10, 1<<9 | 1<<13}}
		if row.Account {
			ap.GeneralCapabilities[2] |= 1 << 15
		}
		o := APOptions{EchoSeconds: &echo, ClientKeepAlive: &keep, EchoMisses: &miss, ClientIdle: &idle, OfflineSelfManage: &on, Ports: []APPort{{ID: 1, VLAN: &vlan}}, Trunk: &on, LEDWiFiSync: &on, Bluetooth: &on, FitFatButton: &on, Account: &APAccount{Username: "audit-user", Password: row.WebPassword}, LegacyAccount: &APAccount{Username: "legacy-user", Password: "legacy-password"}}
		els, err := managementElementsForEdit(o, ap, true)
		if err != nil || len(els) != len(row.Elements) {
			t.Fatal(err, els, row)
		}
		for i, want := range row.Elements {
			kind, value := els[i].Type, els[i].Value
			if kind == 0x25 {
				kind = capwap.Uint16BE(value[6:8])
				value = value[10:]
			}
			if kind != want.Kind || els[i].Type != want.Type || hex.EncodeToString(value) != want.Value {
				t.Fatal(i, kind, value, want)
			}
		}
	}
}

func TestAPConfigurationEditsRemainFIFOWithoutReplayingMasterCallbacks(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	before := len(sendTimingEvents(f))
	entered, _ := holdInterleaveACK(t, f)
	next := m.snapshot()
	next.Version++
	one := uint32(4100)
	next.APDefaults.ClientIdle = &one
	if configurationDispatchKey(cfg) != configurationDispatchKey(next) {
		t.Fatal("base edit revokes unrelated RF/roaming callbacks")
	}
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	first := m.runtimeControls[ap.ID+"/ap-config-edit"]
	m.mu.Unlock()
	if err != nil || first == nil || !first.Submitted {
		t.Fatal(err, first)
	}
	packet := waitMasterRFPacket(t, entered)
	next = m.snapshot()
	next.Version++
	two := uint32(4200)
	next.APDefaults.ClientIdle = &two
	m.mu.Lock()
	err = m.persistConfigLocked(next, managementUser)
	second := m.runtimeControls[ap.ID+"/ap-config-edit"]
	m.mu.Unlock()
	if err != nil || second == nil || !second.Submitted || first == second {
		t.Fatal("second edit waited for ACK or overwrote first receipt", err)
	}
	// A late negative receipt for the first edit must not undo the second DB.
	releaseRFResult(t, f, packet, 1)
	checksumReceiptBarrier(t, m, ap)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	var values []uint32
	f.mu.Lock()
	packets := append([]*capwap.ParsedPacket(nil), f.packets...)
	f.mu.Unlock()
	for _, p := range packets {
		for _, el := range p.Elements {
			if el.Type == 0x17 {
				values = append(values, capwap.Uint32BE(el.Value))
			}
		}
	}
	if !reflect.DeepEqual(values, []uint32{3600, 4100, 4200}) {
		t.Fatal("edits coalesced, reordered or replayed", values)
	}
	if got := sendTimingEvents(f)[before:]; !reflect.DeepEqual(got, []uint16{5, 0x3c, 0xc, 0x17, 0x3d, 5, 0x3c, 0xc, 0x17, 0x3d}) {
		t.Fatal("edit replayed a master callback", got)
	}
	o, _ := effectiveAPOptions(m.snapshot(), ap)
	if o.ClientIdle == nil || *o.ClientIdle != 4200 {
		t.Fatal("old ACK overwrote DB", o)
	}
}

func TestAPConfigurationFailedSubmissionRetainsDurableDBForMasterReplay(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	raw, _ := json.Marshal(ap)
	var missing cweng.APStatus
	_ = json.Unmarshal(raw, &missing)
	m.mu.Lock()
	m.known[ap.ID] = missing
	m.mu.Unlock()
	next := m.snapshot()
	next.Version++
	idle := uint32(4300)
	next.APDefaults.ClientIdle = &idle
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	state := m.status[ap.ID+"/ap-config-edit"]
	m.mu.Unlock()
	if err != nil || state.State != "blocked" {
		t.Fatal(err, state)
	}
	raw, err = os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err = json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	o, _ := effectiveAPOptions(stored, ap)
	if o.ClientIdle == nil || *o.ClientIdle != 3600 {
		t.Fatal("restart would adopt a rejected desired value", o)
	}
	if publicManagement(stored).APManagementDB != nil {
		t.Fatal("internal credential snapshot exposed")
	}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	before := len(privateValues(f, 0x3d))
	m.masterTimeSyncNeeded(ap)
	if err = m.applyAPManagement(context.Background(), ap, m.snapshot()); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	if len(privateValues(f, 0x3d)) != before {
		t.Fatal("master used edit flag1")
	}
	f.mu.Lock()
	var last uint32
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x17 {
				last = capwap.Uint32BE(el.Value)
			}
		}
	}
	f.mu.Unlock()
	if last != 3600 {
		t.Fatal("reconnect replayed failed desired block", last)
	}
}

func TestAPConfigurationAccountImportKeepsLegacyAndEmptyWebPasswordSeparate(t *testing.T) {
	user, password, webUser, webPassword := "legacy-user", "legacy-password", "web-user", ""
	o, err := vendorAPOptions(radioVendorRow(map[string]*string{"username": &user, "password": &password, "account_username": &webUser, "account_password": &webPassword}))
	if err != nil || o.LegacyAccount == nil || o.LegacyAccount.Password != password || o.Account == nil || o.Account.Username != webUser || o.Account.Password != "" {
		t.Fatal("backup conflated independent account DB fields", o, err)
	}
	ap := cweng.APStatus{GeneralCapabilities: []uint32{0, 0, 1 << 15}}
	els, err := managementElementsForEdit(o, ap, true)
	if err != nil || len(els) != 2 {
		t.Fatal(els, err)
	}
	legacy, _ := capwap.ParsePrivApUser(els[0].Value[10:])
	web, _ := capwap.ParsePrivApWebAccount(els[1].Value[10:])
	if string(legacy.Username[:len(user)]) != user || string(legacy.Password[:len(password)]) != password || string(web.Username) != webUser || string(web.Password) != "tyWcQbhc9TefbwK" {
		t.Fatal("legacy3d or web a9 data differs", legacy, web)
	}
	m, e := testController(t)
	m.config.APDefaults = o
	joined := e.APAccount("new-ap")
	if joined == nil || string(joined.Username[:len(user)]) != user {
		t.Fatal("Configure reused Web account for legacy3d", joined)
	}
	public := redactAPOptions(o)
	if public.LegacyAccount.Password != "" || !public.LegacyAccount.HasPassword || o.LegacyAccount.Password != password {
		t.Fatal("legacy credential redaction mutates/leaks DB")
	}
}
