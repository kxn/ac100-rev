package admin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

func regionLinkageFixture() *cweng.RadioLinkage {
	return &cweng.RadioLinkage{DefaultBandwidths: cweng.NumberList{0, 0, 0}, DefaultChannels: cweng.NumberList{149, 149, 149}, Rows: []cweng.RadioLinkageRow{
		{TableMask: 1, Regions: []int{7}, Radios: []cweng.RadioLinkageMember{{Radio: 1, Channels: []int{36}, Bandwidths: []int{0}}}},
		{TableMask: 1, Regions: []int{8}, Radios: []cweng.RadioLinkageMember{{Radio: 3, Channels: []int{149}, Bandwidths: []int{5}}}},
	}}
}

func TestRegionRadioLeavesMatchOriginalV4Instructions(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-region-edit-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Leaves []struct {
			Region, Radio uint8
			Channel       int
			Result        uint32
			NextChannel   int  `json:"next_channel"`
			NextBandwidth int  `json:"next_bandwidth"`
			Support160    bool `json:"support160"`
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil || len(data.Leaves) != 32 {
		t.Fatal(err)
	}
	ap := cweng.APStatus{RadioLinkage: regionLinkageFixture()}
	for _, row := range data.Leaves {
		ch, bw, ok := regionRadioTarget(ap, row.Radio, row.Region, row.Channel)
		if !ok || row.Result != 0 || ch != row.NextChannel || bw != row.NextBandwidth || regionSupports160(ap, row.Region) != row.Support160 {
			t.Fatal("V4 table0/region/channel/BW leaf differs", row, ch, bw, ok)
		}
	}
}

func regionControllerFixture(t *testing.T) (*Manager, *cweng.Engine, *deferredAP, cweng.APStatus, Config) {
	t.Helper()
	m, e, f, ap, cfg := sendTimingFixture(t)
	ap.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25, 0, 2}
	ap.MultiLinkSet, ap.MultiLink = true, 1
	c := cweng.RadioCapability{RadioID: 1, Band: "5 GHz", MaxSSID: 4, MaxClients: 128, MinPower: 10, MaxPower: 30, DefaultPower: 20, Modes: []int{7, 9}, Bandwidths: []int{0, 2, 3, 5}, Channels: []int{36, 149}, SupportAC: true, Support160: true}
	ap.Capabilities = []cweng.RadioCapability{c}
	ap.Radios = 1
	ap.RadioLinkage = regionLinkageFixture()
	r := defaultAPRadio(ap, c)
	ch := 36
	r.Channel = &ch
	setNativeRFChannel(&r, ch)
	r.Advanced.Bandwidth = 3
	cfg.Radios = []RadioSetting{r}
	cfg.Services = nil
	region := uint8(3)
	cfg.APDefaults.RegionCode = &region
	cfg.APRegionDB = map[string]APRegionRecord{ap.ID: {EntryID: ap.EntryID, Region: 3}}
	m.mu.Lock()
	m.config, m.known[ap.ID] = cfg, ap
	m.identities[ap.ID] = apIdentity{ID: ap.EntryID, NativeChecksum: &NativeAPChecksumState{Region: 3}}
	m.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	waitManagementReceipts(t, m, ap)
	return m, e, f, ap, cfg
}

func regionPacketKinds(f *deferredAP) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kinds []string
	for _, p := range f.packets {
		for _, el := range p.Elements {
			if el.Type == 0x1f {
				if el.Value[1] == 1 {
					kinds = append(kinds, "on")
				} else {
					kinds = append(kinds, "off")
				}
			}
			if el.Type == 0x25 {
				if _, ok := privateEnvelopeValue(el.Value, 0x98); ok {
					kinds = append(kinds, "region")
				}
			}
		}
	}
	return kinds
}

func TestRegionEditSubmitsRFThenRegionAndPreservesStationsAndNewDB(t *testing.T) {
	m, _, f, ap, cfg := regionControllerFixture(t)
	mac := [6]byte{2, 8, 7, 6, 5, 4}
	m.clients.StationEvent(cweng.ClientEvent{MAC: mac, APID: ap.ID, Connection: ap.ConnectedAt, RadioID: 1, WLANID: 1, Kind: "associate", Seen: time.Now()})
	start := len(regionPacketKinds(f))
	next := m.snapshot()
	next.Version++
	region := uint8(7)
	next.APDefaults.RegionCode = &region
	if configurationDispatchKey(cfg) != configurationDispatchKey(next) {
		t.Fatal("region edit replays unrelated master callbacks")
	}
	entered, _ := holdInterleaveACK(t, f)
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	gotRegion := m.nativeRegionLocked(ap).Region
	m.mu.Unlock()
	if err != nil || gotRegion != 7 {
		t.Fatal(err, gotRegion)
	}
	packet := waitMasterRFPacket(t, entered)
	if count, _ := m.clients.RadioCount(ap.ID, 1); count != 1 {
		t.Fatal("region emitted an RD-disable/leave callback", count)
	}
	current := effectiveRadioConfig(m.snapshot(), ap).Radios[0]
	if current.Advanced.Bandwidth != 2 || nativeRFChannel(current) != 36 {
		t.Fatal("DB commit waited for ACK", current)
	}
	releaseRFResult(t, f, packet, 1)
	checksumReceiptBarrier(t, m, ap)
	if kinds := regionPacketKinds(f)[start:]; !reflect.DeepEqual(kinds, []string{"off", "on", "region"}) {
		t.Fatal("native region producer order differs", kinds)
	}
	// Both old base and RF snapshots arrived after the live edit.
	if err = m.applyAPManagement(context.Background(), ap, cfg); err != nil {
		t.Fatal(err)
	}
	m.reconcileRadio(context.Background(), ap, cfg.Radios[0], cfg)
	checksumReceiptBarrier(t, m, ap)
	if kinds := regionPacketKinds(f)[start:]; !reflect.DeepEqual(kinds, []string{"off", "on", "region"}) {
		t.Fatal("old snapshot or late rejection undid region DB", kinds)
	}
	raw, err := os.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	var stored Config
	if err = json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.APRegionDB[ap.ID].Region != 7 || len(stored.RegionRadios) != 0 {
		t.Fatal("AP region SQL and RF RAM persistence boundaries differ", stored.APRegionDB, stored.RegionRadios)
	}
	restarted := effectiveRadioConfig(stored, ap).Radios[0]
	if restarted.Advanced.Bandwidth != 3 || nativeRFChannel(restarted) != 36 {
		t.Fatal("RAM-only region common write leaked into saved RF", restarted)
	}
	// An unrelated later save must not promote the RAM common result to SQL.
	next = m.snapshot()
	next.Version++
	m.mu.Lock()
	err = m.persistConfigLocked(next, managementUser)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(m.path)
	if err != nil || json.Unmarshal(raw, &stored) != nil || stored.Radios[0].Advanced.Bandwidth != 3 {
		t.Fatal("later save persisted region common RAM", err, string(raw))
	}
}

func TestRegionImmediateSendFailureKeepsDBButDoesNotArmFinalChecksum(t *testing.T) {
	m, _, _, ap, _ := regionControllerFixture(t)
	raw, _ := json.Marshal(ap)
	var stale cweng.APStatus
	_ = json.Unmarshal(raw, &stale)
	m.mu.Lock()
	m.known[ap.ID] = stale
	delete(m.checksumRequests, ap.ID)
	delete(m.checksumDirect, ap.ID)
	m.mu.Unlock()
	next := m.snapshot()
	next.Version++
	region := uint8(7)
	next.APDefaults.RegionCode = &region
	m.mu.Lock()
	err := m.persistConfigLocked(next, managementUser)
	actual := m.nativeRegionLocked(ap).Region
	requested := m.hasChecksumRequestLocked(ap)
	status := m.status[ap.ID+"/region-edit"]
	m.mu.Unlock()
	if err != nil || actual != 7 || requested || status.State != "blocked" {
		t.Fatal("native failure boundary differs", err, actual, requested, status)
	}
	r := effectiveRadioConfig(m.snapshot(), ap).Radios[0]
	if r.Advanced.Bandwidth != 2 {
		t.Fatal("failed RF sender rolled back common DB", r)
	}
}

func TestRegionPendingMasterReadsCurrentRegionBeforeSubmittingOldSnapshot(t *testing.T) {
	m, _, f, ap, old := regionControllerFixture(t)
	start := len(privateValues(f, 0x98))
	m.mu.Lock()
	m.writeRegionDBLocked(ap, 7)
	delete(m.applied, ap.ID+"/ap-settings")
	m.mu.Unlock()
	if err := m.applyAPManagement(context.Background(), ap, old); err != nil {
		t.Fatal(err)
	}
	checksumReceiptBarrier(t, m, ap)
	values := privateValues(f, 0x98)[start:]
	m.mu.Lock()
	actual := m.nativeRegionLocked(ap).Region
	m.mu.Unlock()
	if len(values) != 1 || len(values[0]) != 1 || values[0][0] != 7 || actual != 7 {
		t.Fatal("pending master replay restored pre-edit region", values, actual)
	}
}

func TestRegionMeshRecursionUsesPreorderAndModelFallbackAcrossOfflineNodes(t *testing.T) {
	m, e, f, ap, cfg := regionControllerFixture(t)
	ap = frequencyRoleAP(1, ap, "")
	ap.MultiLinkSet, ap.MultiLink = true, 1
	ap.RadioLinkage = nil
	child := frequencyRoleAP(4, cweng.APStatus{ID: "child", EntryID: 9, ModelID: 1, HardwareVersion: "1.0", GeneralCapabilities: []uint32{1 << 4, 0, 2}, ConnectedAt: ap.ConnectedAt}, ap.ID)
	grand := frequencyRoleAP(6, cweng.APStatus{ID: "grand", EntryID: 8, ModelID: 2, HardwareVersion: "1.0", GeneralCapabilities: []uint32{1 << 4, 0, 2}, ConnectedAt: ap.ConnectedAt}, child.ID)
	last := frequencyRoleAP(4, cweng.APStatus{ID: "last", EntryID: 2, ModelID: 1, HardwareVersion: "1.0", GeneralCapabilities: []uint32{0}, ConnectedAt: ap.ConnectedAt}, ap.ID)
	path := filepath.Join(t.TempDir(), "apdb.json")
	if err := os.WriteFile(path, []byte(`{"ap_list":[{"id":1,"models":[{"hwver":"1.0","region_list":[{"region_code":7}]}]},{"id":2,"models":[{"hwver":"1.0","region_list":[{"region_code":8}]}]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := cweng.LoadAPDB(path)
	if err != nil {
		t.Fatal(err)
	}
	e.UseAPDB(db)
	cfg.APProfiles = []APProfile{{AP: ap.ID}, {AP: child.ID}, {AP: grand.ID}, {AP: last.ID}}
	cfg.Radios = nil
	m.mu.Lock()
	m.config = cfg
	m.known[ap.ID] = ap
	for _, node := range []cweng.APStatus{child, grand, last} {
		m.known[node.ID] = node
		m.identities[node.ID] = apIdentity{ID: node.EntryID, NativeChecksum: &NativeAPChecksumState{Region: 3}}
	}
	m.regionMeshOrder = nil
	order := m.regionDescendantsLocked(ap.ID)
	if len(order) != 3 || order[0].ID != child.ID || order[1].ID != grand.ID || order[2].ID != last.ID {
		m.mu.Unlock()
		t.Fatal("Mesh tree sorted IDs instead of preserving insertion preorder", order)
	}
	d, o, err := m.setRegionLocked(ap, 7, map[string]bool{})
	got := []uint8{m.nativeRegionLocked(ap).Region, m.nativeRegionLocked(child).Region, m.nativeRegionLocked(grand).Region, m.nativeRegionLocked(last).Region}
	m.mu.Unlock()
	finishLEDNotifications(m, d, nil)
	for _, v := range o {
		v.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(v.ap, v.flight, err) })
	}
	if err != nil || !reflect.DeepEqual(got, []uint8{7, 7, 0, 3}) {
		t.Fatal("native recursive write/fallback differs", err, got)
	}
	checksumReceiptBarrier(t, m, ap)
	if values := privateValues(f, 0x98); values[len(values)-1][0] != 7 {
		t.Fatal("CAP region missing", values)
	}
	// Group edits and reconnects must not reorder an existing Mesh child.
	m.mu.Lock()
	m.config.APProfiles = []APProfile{{AP: last.ID}, {AP: grand.ID}, {AP: child.ID}, {AP: ap.ID}}
	m.syncRegionMeshOrderLocked()
	again := m.regionDescendantsLocked(ap.ID)
	m.mu.Unlock()
	if !reflect.DeepEqual([]string{again[0].ID, again[1].ID, again[2].ID}, []string{child.ID, grand.ID, last.ID}) {
		t.Fatal("group edit changed native Mesh traversal", again)
	}
}

func regionDisabledMeshFixture(t *testing.T) (*Manager, *deferredAP, *deferredAP, cweng.APStatus, cweng.APStatus) {
	t.Helper()
	m, e, f, parent, cfg := regionControllerFixture(t)
	cf, child := newDeferredAP(t, e)
	parent = frequencyRoleAP(1, parent, "")
	parent.MultiLinkSet, parent.MultiLink = true, 1
	child = frequencyRoleAP(4, child, parent.ID)
	child.MeshPAPKnown = false
	child.MultiLinkSet, child.MultiLink = true, 1
	child.Capabilities = append([]cweng.RadioCapability(nil), parent.Capabilities...)
	child.Radios = 1
	child.GeneralCapabilities = []uint32{1<<4 | 1<<24 | 1<<25}
	child.RadioLinkage = nil
	off := false
	cfg.Radios[0] = cloneRadio(cfg.Radios[0])
	cfg.Radios[0].Enabled = &off
	re := cloneRadio(cfg.Radios[0])
	re.AP = child.ID
	cfg.Radios = append(cfg.Radios, re)
	cfg.Services = []Service{{ID: "service", SSID: "Office", Security: "open", Enabled: true, Radios: []uint8{1}}}
	cfg.APProfiles = []APProfile{{AP: parent.ID}, {AP: child.ID}}
	m.mu.Lock()
	m.config = cfg
	m.known[parent.ID], m.known[child.ID] = parent, child
	m.config.meshInventory = m.known
	m.identities[child.ID] = apIdentity{ID: child.EntryID, NativeChecksum: &NativeAPChecksumState{Region: 3}}
	m.radioOperationLocked(child, 1, false).Operation = 3
	m.mu.Unlock()
	for _, ap := range []cweng.APStatus{parent, child} {
		if _, err := m.allocate(ap.ID, "service", 1, 4); err != nil {
			t.Fatal(err)
		}
	}
	return m, f, cf, parent, child
}

func TestRegionDisabledCAPEnableCallbackUpdatesREWithoutOpeningCAPWLAN(t *testing.T) {
	m, f, cf, parent, child := regionDisabledMeshFixture(t)
	m.mu.Lock()
	d, o, err := m.setRegionLocked(parent, 7, map[string]bool{})
	current := effectiveRadioConfig(m.config, child)
	parentCfg := effectiveRadioConfig(m.config, parent)
	m.mu.Unlock()
	finishLEDNotifications(m, d, nil)
	for _, v := range o {
		v.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(v.ap, v.flight, err) })
	}
	if err != nil || radioDisabled(current, child.ID, 1) || !radioDisabled(parentCfg, parent.ID, 1) {
		t.Fatal("Mesh RD-enable changed wrong configured enable byte", err, current.Radios, parentCfg.Radios)
	}
	checksumReceiptBarrier(t, m, parent)
	checksumReceiptBarrier(t, m, child)
	for _, v := range o {
		select {
		case <-v.flight.Done:
			if v.flight.Error != nil {
				t.Fatal(v.flight.Error)
			}
		case <-time.After(time.Second):
			t.Fatal("region RD-enable WLAN worker did not drain")
		}
	}
	f.mu.Lock()
	parentAdd := false
	for _, p := range f.packets {
		for _, el := range p.Elements {
			parentAdd = parentAdd || el.Type == 0x400
		}
	}
	f.mu.Unlock()
	cf.mu.Lock()
	childAdd := false
	for _, p := range cf.packets {
		for _, el := range p.Elements {
			childAdd = childAdd || el.Type == 0x400
		}
	}
	cf.mu.Unlock()
	if parentAdd || !childAdd {
		t.Fatal("final ADD consumer must recheck current RF DB status", parentAdd, childAdd)
	}
}

func TestRegionMeshEnablePersistsOnlyStatusAfterSubmissionAcceptance(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "sender-failed"}[failure], func(t *testing.T) {
			m, _, _, parent, child := regionDisabledMeshFixture(t)
			m.mu.Lock()
			m.config.Services = nil
			if failure {
				raw, _ := json.Marshal(child)
				var stale cweng.APStatus
				_ = json.Unmarshal(raw, &stale)
				m.known[child.ID] = stale
			}
			d, o := m.regionMeshEnableLocked(parent, 1)
			live := effectiveRadioConfig(m.config, child)
			durable := inheritedRadioSettings(m.config, child.ID)[0]
			m.mu.Unlock()
			finishLEDNotifications(m, d, nil)
			for _, v := range o {
				v.ticket.OnComplete(func(_ cweng.CommandResult, err error) { m.finishWLANPacket(v.ap, v.flight, err) })
			}
			if radioDisabled(live, child.ID, 1) || durable.Enabled == nil || *durable.Enabled == failure || durable.Advanced.Bandwidth != 3 {
				t.Fatal("RAM enable or status-only SQL acceptance boundary differs", failure, live.Radios, durable)
			}
		})
	}
}

func TestRegionChecksumProjectionUsesSnapshotRegionDBInsteadOfInventoryMirror(t *testing.T) {
	m, _ := testController(t)
	evidence := readNativeChecksumAdapterOracle(t)
	row := nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3}
	ap, cfg := configureNativeChecksumFixture(t, m, cweng.APStatus{ID: "region-snapshot"}, evidence, row)
	cfg.APRegionDB = map[string]APRegionRecord{ap.ID: {EntryID: ap.EntryID, Region: 7}}
	m.mu.Lock()
	m.config = cfg
	before := cfg
	before.APRegionDB = map[string]APRegionRecord{ap.ID: {EntryID: ap.EntryID, Region: 3}}
	a, err1 := m.nativeConfigurationDatabaseLocked(ap, before)
	b, err2 := m.nativeConfigurationDatabaseLocked(ap, cfg)
	m.mu.Unlock()
	if err1 != nil || err2 != nil || a.Region != 3 || b.Region != 7 || a.Checksum() == b.Checksum() {
		t.Fatal("checksum snapshot borrowed another region DB epoch", a.Region, b.Region, err1, err2)
	}
}

func TestRegionLateChecksumProducerReadsLiveDBAndDeletionCapturesRAM(t *testing.T) {
	m, _, ap := multicastDispatchFixture(t)
	m.inventoryMu.Lock()
	m.mu.Lock()
	ap, cfg := configureNativeChecksumFixture(t, m, ap, readNativeChecksumAdapterOracle(t), nativeChecksumAdapterRow{Cap43: true, Cap63: true, Cap65: true, RadioMask: 3})
	cfg.APRegionDB = map[string]APRegionRecord{ap.ID: {EntryID: ap.EntryID, Region: 3}}
	m.config, m.known[ap.ID] = cfg, ap
	old := cfg
	old.dispatchSnapshot, old.dispatchGeneration = true, m.configurationGeneration
	oldDB, e1 := m.nativeConfigurationDatabaseLocked(ap, old)
	m.writeRegionDBLocked(ap, 7)
	m.retainRegionRadioLocked(ap, cfg.Radios[0], 149, 2)
	liveDB, e2 := m.nativeConfigurationDatabaseLocked(ap, m.config)
	d, valid := m.submitChecksumCommitLocked(context.Background(), ap, old, old, m.masterPolicyGenerations[ap.ID], m.batchRevision[ap.ID], "old-worker", true, time.Unix(100, 0))
	timer := m.checksumTimers[ap.ID]
	if e1 != nil || e2 != nil || !valid || d != nil || timer == nil || timer.Pending == nil || timer.Pending.Sum != liveDB.Checksum() || timer.Pending.Sum == oldDB.Checksum() {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		t.Fatal("late worker restored pre-region checksum", e1, e2, valid, d, timer)
	}
	deletion := m.config
	deletion.Services = append([]Service(nil), deletion.Services...)
	deletion.Services[0].Deleting = true
	m.captureWLANDeleteChecksumLocked(ap, deletion)
	source := m.checksumSources[ap.ID]
	if source == nil || len(source.Before.RegionRadios) != 1 || len(source.After.RegionRadios) != 1 || source.After.RegionRadios[0].Channel != 149 {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		t.Fatal("DELETE source lost RAM-only region RF", source)
	}
	m.retainRegionRadioLocked(ap, cfg.Radios[0], 36, 0)
	if source.After.RegionRadios[0].Channel != 149 {
		m.mu.Unlock()
		m.inventoryMu.Unlock()
		t.Fatal("later region callback changed saved DELETE source")
	}
	m.mu.Unlock()
	m.inventoryMu.Unlock()
}
