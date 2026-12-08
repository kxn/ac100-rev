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
	"uacgo/cweng"
)

func nativeRFEditorExpectedRecord(t *testing.T, index int) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../docs/native-rf-edit-database-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct{ Rows []struct{ After string } }
	if err = json.Unmarshal(raw, &data); err != nil || len(data.Rows) != 8 {
		t.Fatal("missing native RF editor DB evidence", err)
	}
	b, err := hex.DecodeString(data.Rows[index].After)
	if err != nil || len(b) != 84 {
		t.Fatal("bad native RF record", err)
	}
	return b
}

func regionRFEditorFixture(t *testing.T) (*Manager, cweng.APStatus, RadioSetting) {
	t.Helper()
	m, _ := testController(t)
	c := cweng.RadioCapability{RadioID: 1, Band: "5 GHz", MaxSSID: 4, MaxClients: 128, MinPower: 10, MaxPower: 30, DefaultPower: 20, Modes: []int{7, 9}, Bandwidths: []int{0, 2, 3}, Channels: []int{36, 40, 44, 48, 149}, SupportAC: true}
	ap := cweng.APStatus{ID: "02:00:00:00:00:01", EntryID: 1, Online: true, State: "RUN", ConnectedAt: time.Now(), Capabilities: []cweng.RadioCapability{c}}
	r := defaultAPRadio(ap, c)
	ch := 36
	r.Channel, r.Advanced.Bandwidth = &ch, 3
	setNativeRFChannel(&r, ch)
	p := defaultMobility()
	p.ModeSource, p.NetworkMode, p.CurrentMode = v4ModeSource, 2, 2
	m.mu.Lock()
	m.config = Config{Mobility: &p, Radios: []RadioSetting{r}, APProfiles: []APProfile{{AP: ap.ID}}}
	m.known[ap.ID] = ap
	m.identities[ap.ID] = apIdentity{ID: ap.EntryID, NativeChecksum: &NativeAPChecksumState{Region: 3}}
	m.retainRegionRadioLocked(ap, r, 36, 2)
	m.mu.Unlock()
	return m, ap, r
}

func TestRegionRFEditorOverwritesCommonEvenWhenItsFingerprintIsUnchanged(t *testing.T) {
	m, ap, durable := regionRFEditorFixture(t)
	want := nativeRFEditorExpectedRecord(t, 6)
	a := *durable.Advanced
	a.Beacon = int(binary.BigEndian.Uint16(want[32:34])) // Excluded from the old region common fingerprint.
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: ap.ID, Radio: 1, Advanced: &a})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	live := effectiveRadioConfig(m.config, ap).Radios[0]
	state := m.config.RegionRadios[0]
	m.mu.Unlock()
	if live.Advanced.Bandwidth != int(want[10]) || live.Advanced.Beacon != a.Beacon || state.Common {
		t.Fatal("ordinary full RF DB write retained earlier region common", live, state)
	}
}

func TestRegionRFOffPreservesRAMCommonAndDoesNotRunPeerLinkage(t *testing.T) {
	m, ap, _ := regionRFEditorFixture(t)
	want := nativeRFEditorExpectedRecord(t, 7)
	off := false
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: ap.ID, Radio: 1, Enabled: &off, Channel: new(int), Advanced: &RadioAdvanced{Mode: 13}})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	live := effectiveRadioConfig(m.config, ap).Radios[0]
	saved := m.config.Radios[0]
	m.mu.Unlock()
	if live.Enabled == nil || *live.Enabled != (want[72] != 0) || live.Advanced.Bandwidth != int(want[10]) || saved.Advanced.Bandwidth != 3 {
		t.Fatal("OFF overwrote RAM common or saved it as a permanent RF preference", live, saved)
	}
	// The native OFF branch also bypasses linked modification. A row
	// matching the OFF source must not retune its still-enabled peer.
	ap = linkedAPFixture()
	ap.ID = "02:00:00:00:00:02"
	ap.RadioLinkage.Rows[0].Regions = nil
	ap.RadioLinkage.Rows[0].Radios[0].StatusMask = 2
	ap.RadioLinkage.Rows[0].Radios[0].EqualChannel = false
	ap.RadioLinkage.Rows[0].Radios[1].EqualChannel = false
	ap.RadioLinkage.Rows[0].Radios[1].Channels = []int{44}
	cfg := linkedConfig(ap, 40, 36)
	m.mu.Lock()
	m.config.Radios, m.config.APProfiles, m.config.RegionRadios = cfg.Radios, []APProfile{{AP: ap.ID}}, nil
	m.known = map[string]cweng.APStatus{ap.ID: ap}
	m.mu.Unlock()
	w = callManagement(t, m, "POST", "radios", RadioSetting{AP: ap.ID, Radio: 1, Enabled: &off})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if *m.config.Radios[1].Channel != 36 {
		t.Fatal("OFF editor executed an extra RRST peer retune", m.config.Radios[1])
	}
}

func TestRegionRFRepeatedDurableWriteWakesProducerAndRejectsOldRFView(t *testing.T) {
	m, _, f, ap, cfg := regionControllerFixture(t)
	m.mu.Lock()
	m.retainRegionRadioLocked(ap, cfg.Radios[0], 36, 2)
	m.mu.Unlock()
	old := m.snapshot()
	oldRadio := effectiveRadioConfig(old, ap).Radios[0]
	next := m.snapshot()
	next.Version++
	next.regionRFEdits = map[radioSlot]regionRFEdit{{ap.ID, 1}: {Common: true}}
	for {
		select {
		case <-m.configurationWake:
		default:
			goto drained
		}
	}
drained:
	m.mu.Lock()
	generation := m.configurationGeneration
	err := m.persistConfigLocked(next, managementUser)
	newGeneration := m.configurationGeneration
	m.mu.Unlock()
	if err != nil || generation != newGeneration {
		t.Fatal("runtime-only RF write failed or replayed all master callbacks", err, generation, newGeneration)
	}
	select {
	case <-m.configurationWake:
	default:
		t.Fatal("repeating durable input failed to wake the changed RAM producer")
	}
	start := len(regionPacketKinds(f))
	m.reconcileRadio(context.Background(), ap, oldRadio, old)
	checksumReceiptBarrier(t, m, ap)
	if got := regionPacketKinds(f)[start:]; fmt.Sprint(got) != "[off on]" {
		t.Fatal("old region worker did not submit the current normal RF DB", got)
	}
	values := privateValues(f, 8)
	if len(values) == 0 || len(values[len(values)-1]) < 3 || values[len(values)-1][2] != 3 {
		t.Fatal("old worker sent obsolete region bandwidth to the AP", values)
	}
	m.mu.Lock()
	actual := effectiveRadioConfig(m.config, ap).Radios[0]
	m.mu.Unlock()
	if actual.Advanced.Bandwidth != 3 {
		t.Fatal("old RF view was restored", actual)
	}
	raw, err := os.ReadFile(m.path)
	var saved Config
	if err != nil || json.Unmarshal(raw, &saved) != nil || len(saved.RegionRadios) != 0 || saved.Radios[0].Advanced.Bandwidth != 3 {
		t.Fatal("runtime producer intent leaked into persistent configuration", err, string(raw))
	}
}

func TestRegionRFOffDoesNotReviveAnAlreadyReplacedCommonRow(t *testing.T) {
	m, ap, _ := regionRFEditorFixture(t)
	m.mu.Lock()
	level := 9
	m.config.Radios[0] = cloneRadio(m.config.Radios[0])
	m.config.Radios[0].PowerLevel = &level
	current := effectiveRadioConfig(m.config, ap).Radios[0]
	m.mu.Unlock()
	if current.Advanced.Bandwidth != 3 {
		t.Fatal("fixture's independent RF input did not replace the old region result")
	}
	off := false
	w := callManagement(t, m, "POST", "radios", RadioSetting{AP: ap.ID, Radio: 1, Enabled: &off})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.mu.Lock()
	current = effectiveRadioConfig(m.config, ap).Radios[0]
	m.mu.Unlock()
	if current.Advanced.Bandwidth != 3 {
		t.Fatal("rebasing an OFF write revived an obsolete region common row", current)
	}
}
