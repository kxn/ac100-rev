package admin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestV4RRSTPeerValuesAndWriteIntentMatchOriginalCoordinator(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-rrst-peer-submission-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Rows []struct {
			RRST                bool
			Kind                string
			Enabled             bool
			SourceMode          int `json:"source_mode"`
			Before, After, Unit string
			Writes              []string
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil || len(data.Rows) != 49 {
		t.Fatal("missing native linked coordinator evidence", err, len(data.Rows))
	}
	for _, row := range data.Rows {
		before, _ := hex.DecodeString(row.Before)
		after, _ := hex.DecodeString(row.After)
		unit, _ := hex.DecodeString(row.Unit)
		if len(before) != 84 || len(after) != 84 || len(unit) != 218 {
			t.Fatal("invalid native record")
		}
		ap := linkedAPFixture()
		ap.RadioLinkage.TableID = 1
		ap.RadioLinkage.Rows[0].TableMask = 2
		ap.RadioLinkage.Rows[0].Regions = nil
		src := &ap.RadioLinkage.Rows[0].Radios[0]
		src.Channels, src.Bandwidths, src.EqualChannel = []int{36}, []int{1}, row.Kind == "equal"
		member := &ap.RadioLinkage.Rows[0].Radios[1]
		member.Channels, member.Bandwidths, member.EqualChannel = nil, nil, row.Kind == "equal"
		for i := 14; i < 116; i += 2 {
			ch := int(unit[i])<<8 | int(unit[i+1])
			if ch == 0 {
				break
			}
			member.Channels = append(member.Channels, ch)
		}
		for bit := 0; bit < 6; bit++ {
			if unit[12]&(1<<bit) != 0 {
				member.Bandwidths = append(member.Bandwidths, bit)
			}
		}
		cfg := linkedConfig(ap, 36, int(before[12])<<8|int(before[13]))
		p := defaultMobility()
		p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
		cfg.Mobility = &p
		own := *cfg.Radios[0].Advanced
		own.Mode = row.SourceMode
		cfg.Radios[0].Advanced = &own
		peer := cloneRadio(cfg.Radios[1])
		peer.Advanced.Mode, peer.Advanced.Bandwidth = int(before[9]), int(before[10])
		peer.Enabled = &row.Enabled
		cfg.Radios[1] = peer
		original := cloneRadio(peer)
		var got RadioSetting
		var changed bool
		if row.RRST {
			if err := planRadioLinkage(&cfg, ap, 1); err != nil {
				t.Fatal(row.Kind, err)
			}
			got, _ = linkageRadioState(cfg, ap, 3)
			changed = cfg.linkedRFEdits[radioSlot{ap.ID, 3}]
		} else {
			used := []int{36}
			got, changed = v4RRSTPeer(cfg.Radios[0], peer, ap.Capabilities[1], *member, row.Kind == "equal", &used)
		}
		wantCh := int(int16(uint16(after[12])<<8 | uint16(after[13])))
		if nativeRFChannel(got) != wantCh || got.Advanced.Mode != int(after[9]) || got.Advanced.Bandwidth != int(after[10]) || changed != (len(row.Writes) != 0) || !reflect.DeepEqual(peer, original) {
			t.Fatal("native RRST peer values/write flag differ", row, got, changed)
		}
	}
}

func TestV4RRSTDoesNotModifyAnOppositeBandPeer(t *testing.T) {
	ap := linkedAPFixture()
	two := ap.Capabilities[1]
	two.RadioID, two.Band = 2, "2.4 GHz"
	ap.Capabilities = append(ap.Capabilities, two)
	row := &ap.RadioLinkage.Rows[0]
	row.Radios[0].Bandwidths, row.Radios[1].Bandwidths = []int{1}, []int{1}
	row.Radios = append(row.Radios, cweng.RadioLinkageMember{Radio: 2, StatusMask: 3, Bandwidths: []int{1}, Channels: []int{36}})
	cfg := linkedConfig(ap, 36, 44)
	p := defaultMobility()
	p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
	cfg.Mobility = &p
	peer := cloneRadio(cfg.Radios[1])
	peer.Radio = 2
	peer.Advanced.Bandwidth = 3
	putLinkedRadio(&cfg, peer)
	original, _ := linkageRadioState(cfg, ap, 2)
	if err := planRadioLinkage(&cfg, ap, 1); err != nil {
		t.Fatal(err)
	}
	got, _ := linkageRadioState(cfg, ap, 2)
	if !reflect.DeepEqual(got, original) || cfg.linkedRFEdits[radioSlot{ap.ID, 2}] {
		t.Fatal("native same-frequency lookup was expanded to another band", got)
	}
}

func TestV4RRSTRepeatedPeerWriteIsConsumedOnceAndDisabledPeerDoesNotSend(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			m, _ := testController(t)
			ap := linkedAPFixture()
			ap.ConnectedAt = time.Now()
			ap.RadioLinkage.TableID = 1
			for i := range ap.RadioLinkage.Rows[0].Radios {
				ap.RadioLinkage.Rows[0].Radios[i].Bandwidths = []int{1}
			}
			cfg := linkedConfig(ap, 36, 44)
			p := defaultMobility()
			p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
			cfg.Mobility = &p
			cfg.Radios[0].Advanced = cloneRadio(cfg.Radios[0]).Advanced
			cfg.Radios[0].Advanced.Mode = 9
			cfg.Radios[1].Advanced = cloneRadio(cfg.Radios[1]).Advanced
			cfg.Radios[1].Advanced.Mode = 7
			cfg.Radios[1].Enabled = &enabled
			m.mu.Lock()
			defer m.mu.Unlock()
			m.config, m.known[ap.ID] = cfg, ap
			key := ap.ID + "/radio:3"
			for i := 0; i < 2; i++ {
				next := m.config
				if err := planRadioLinkage(&next, ap, 1); err != nil || !next.linkedRFEdits[radioSlot{ap.ID, 3}] {
					t.Fatal("unchanged peer did not request native write", err)
				}
				m.applied[key] = "previous"
				for len(m.configurationWake) > 0 {
					<-m.configurationWake
				}
				next.Version++
				if err := m.persistConfigLocked(next, managementUser); err != nil {
					t.Fatal(err)
				}
				if len(m.config.linkedRFEdits) != 0 || len(m.configurationWake) == 0 || enabled && m.applied[key] != "" || !enabled && m.status[key].State != "skipped" {
					t.Fatal("native write intent not consumed/woken", enabled, m.status[key])
				}
			}
			m.applied[key] = "accepted"
			next := m.config
			next.Version++
			if err := m.persistConfigLocked(next, managementUser); err != nil || m.applied[key] != "accepted" {
				t.Fatal("unrelated save replayed consumed peer write", err)
			}
			if !enabled {
				setting, _ := linkageRadioState(m.config, ap, 3)
				setting.Frequency = nil
				m.applied[key] = configurationKey(setting, ap.ConnectedAt)
				m.mu.Unlock()
				m.reconcileRadio(context.Background(), ap, setting, m.config)
				m.mu.Lock()
				if m.radioFlights[radioSlot{ap.ID, 3}] != nil {
					t.Fatal("disabled native peer produced an OFF command")
				}
			}
		})
	}
}
