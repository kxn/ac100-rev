package admin

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestWLANADDPayloadsMatchOriginalWorkerAndSerializers(t *testing.T) {
	data, err := os.ReadFile("../../docs/wlan-add-worker-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Cap63, Cap32, WPA3, MLO bool
			Encryption              int
			Enabled                 bool
			Columns                 map[string]*string
			Packets                 []struct {
				Type     uint32
				Elements []struct {
					Type  uint16
					Value string
				}
			}
		}
	}
	if err := json.Unmarshal(data, &evidence); err != nil || len(evidence.Rows) != 96 {
		t.Fatal("missing native ADD construction vectors", err)
	}
	for _, row := range evidence.Rows {
		t.Run(fmt.Sprintf("c63_%v_c32_%v_enc%d_enable%v_wpa3%v_mlo%v", row.Cap63, row.Cap32, row.Encryption, row.Enabled, row.WPA3, row.MLO), func(t *testing.T) {
			service, supported, err := convertVendorService(radioVendorRow(row.Columns))
			if err != nil || !supported {
				t.Fatal(err)
			}
			service.WLAN = 1
			ap := cweng.APStatus{GeneralCapabilities: []uint32{1<<13 | 1<<17, 0}, SubCapabilities: map[uint16]uint32{0x5f: 2}, Capabilities: []cweng.RadioCapability{{RadioID: 1, SupportWPA3: row.WPA3}}}
			if row.Cap63 {
				ap.GeneralCapabilities[1] |= 1 << 31
			}
			if row.Cap32 {
				ap.GeneralCapabilities[1] |= 1
			}
			got := []cweng.CommandRequest{{Type: capwap.MsgIe1, Elements: wlanAddElements(service, 1, ap)}}
			for _, el := range wlanAddExtraElements(service, 1, ap) {
				got = append(got, cweng.CommandRequest{Type: 7, Elements: []capwap.Element{el}})
			}
			if len(got) != len(row.Packets) {
				t.Fatalf("packet count %d native %d", len(got), len(row.Packets))
			}
			for i, packet := range got {
				want := row.Packets[i]
				if packet.Type != want.Type || len(packet.Elements) != len(want.Elements) {
					t.Fatal("native command boundary differs", i, packet, want)
				}
				for j, el := range packet.Elements {
					typ, value := el.Type, el.Value
					if typ == 0x25 {
						typ = binary.BigEndian.Uint16(value[6:8])
						value = value[10:]
					}
					if typ != want.Elements[j].Type || hex.EncodeToString(value) != want.Elements[j].Value {
						t.Fatalf("packet%d element%d type%x/%x value %x native %s", i, j, typ, want.Elements[j].Type, value, want.Elements[j].Value)
					}
				}
			}
		})
	}
}

func TestWLANCapability63DisableUsesADDEnableFlagButUnbindUsesDELETE(t *testing.T) {
	m, _, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = append(ap.GeneralCapabilities, 1<<31|1<<11)
	cfg.Services[0].Enabled = false
	options := serviceOptions(cfg.Services[0])
	options.NASID = "retained-native-nas"
	options.Multicast = &MulticastOptions{ConfigureGlobal: true, GlobalSnooping: true, Snooping: true}
	cfg.Services[0].Options = &options
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.config = cfg
	// This entrypoint isolates the per-service listener from the enter-RUN
	// master multicast replay.
	m.wlanPacketStateLocked(ap).MulticastMaster = false
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := m.apply(ctx, ap, cfg.Services[0], cfg); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	count := len(f.packets)
	found := false
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x403 {
				t.Error("cap63 disable became an unbind")
			}
			if el.Type == 0x25 && binary.BigEndian.Uint16(el.Value[6:8]) == 0x94 {
				value := el.Value[10:]
				n := int(binary.BigEndian.Uint16(value[8:10]))
				if string(value[10:10+n]) != options.NASID || value[10+n] != 0 {
					t.Errorf("disabled NAS/enable fields %x", value)
				}
				found = true
			}
		}
	}
	f.mu.Unlock()
	if count != 1 {
		t.Fatal("disabled ADD expanded to unrelated service producers", count)
	}
	if !found || m.assigned(ap.ID, cfg.Services[0].ID, 1) != 1 {
		t.Fatal("disabled configured binding not constructed")
	}
	cfg.Services = append([]Service(nil), cfg.Services...)
	cfg.Services[0].Deleting = true
	m.mu.Lock()
	m.config = cfg
	err := m.prepareWLANUnbindsLocked(ap, cfg)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.deleteUnboundWLANs(ctx, ap); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	deleted := false
	for _, p := range f.packets[count:] {
		for _, el := range p.Elements {
			deleted = deleted || el.Type == 0x403
		}
	}
	if !deleted {
		t.Fatal("real logical unbind lost physical DELETE")
	}
}

func TestWLANNASIDImportMatchesOriginalWorkerBoundaries(t *testing.T) {
	data, err := os.ReadFile("../../docs/wlan-add-worker-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Columns map[string]*string
			Packets []struct {
				Elements []struct {
					Type  uint16
					Value string
				}
			}
		} `json:"nas_rows"`
	}
	if err := json.Unmarshal(data, &evidence); err != nil || len(evidence.Rows) != 4 {
		t.Fatal("missing native NAS-ID boundary inputs", err)
	}
	for _, row := range evidence.Rows {
		service, supported, err := convertVendorService(radioVendorRow(row.Columns))
		if err != nil || !supported {
			t.Fatal(err)
		}
		service.WLAN = 1
		ap := cweng.APStatus{GeneralCapabilities: []uint32{0, 1 << 31}}
		got := wlanAddElements(service, 1, ap)[1].Value[10:]
		want := row.Packets[0].Elements[1]
		if want.Type != 0x94 || hex.EncodeToString(got) != want.Value {
			t.Fatalf("NAS-ID boundary len%d: %x native %s", len(*row.Columns["ssid_id"]), got, want.Value)
		}
	}
}
