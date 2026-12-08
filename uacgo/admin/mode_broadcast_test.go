package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/cweng"
)

func TestModeBroadcastTraversalMatchesOriginalMemberLists(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-mode-broadcast-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Groups []int
			APs    []struct {
				ID, Group, Role int
				Active          *bool
				Capabilities    []int
			}
			Moves        [][]json.RawMessage
			Mode         int
			Callbacks    [][]json.RawMessage
			PhaseResults []int `json:"phase_results"`
			AllFailed    bool  `json:"all_senders_failed"`
			Result       int
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 32 {
		t.Fatal("missing complete native mode/list traversal evidence", err)
	}
	for index, row := range evidence.Rows {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			m, _ := testController(t)
			p := defaultV4Mobility()
			p.NetworkMode = row.Mode
			cfg := Config{Mobility: &p}
			groupName := func(group int) string {
				if group == 0 {
					return ""
				}
				return fmt.Sprintf("g%d", group)
			}
			for _, group := range row.Groups {
				if group != 0 {
					cfg.Groups = append(cfg.Groups, APGroup{ID: groupName(group), Name: groupName(group)})
				}
			}
			m.mu.Lock()
			m.known = map[string]cweng.APStatus{}
			for _, input := range row.APs {
				id := fmt.Sprintf("ap%d", input.ID)
				ap := cweng.APStatus{ID: id, EntryID: uint32(input.ID), Online: input.Active == nil || *input.Active, State: "RUN", ConnectedAt: time.Unix(100, 0)}
				if input.Role == 7 {
					ap.ProductType = 2
				}
				ap.GeneralCapabilities = make([]uint32, 3)
				caps := input.Capabilities
				if caps == nil {
					caps = []int{25, 72}
				}
				for _, c := range caps {
					ap.GeneralCapabilities[c/32] |= uint32(1) << uint(c%32)
				}
				m.known[id] = ap
				cfg.APProfiles = append(cfg.APProfiles, APProfile{AP: id, Group: groupName(input.Group)})
			}
			m.config = cfg
			m.syncAPTraversalLocked(cfg, true)
			for _, move := range row.Moves {
				var ids []int
				var group int
				if len(move) != 2 || json.Unmarshal(move[0], &ids) != nil || json.Unmarshal(move[1], &group) != nil {
					m.mu.Unlock()
					t.Fatal("invalid native move", move)
				}
				for _, id := range ids {
					for i := range cfg.APProfiles {
						if cfg.APProfiles[i].AP == fmt.Sprintf("ap%d", id) {
							cfg.APProfiles[i].Group = groupName(group)
						}
					}
				}
				m.syncAPTraversalLocked(cfg, false)
			}
			m.config = cfg
			m.broadcastModeChangeLocked()
			got := m.modeBroadcast
			m.mu.Unlock()
			if got.Result != row.Result || len(got.Calls) != len(row.Callbacks) {
				t.Fatal("global callback traversal/result differs", got, row.Callbacks)
			}
			for i, call := range got.Calls {
				var kind string
				var id, group int
				pair := row.Callbacks[i]
				if len(pair) != 3 || json.Unmarshal(pair[0], &kind) != nil || json.Unmarshal(pair[1], &id) != nil || json.Unmarshal(pair[2], &group) != nil {
					t.Fatal("invalid native callback record", pair)
				}
				wantKind := "roaming"
				if kind == "9d" {
					wantKind = "roaming-mode"
				}
				if call.Kind != wantKind || call.AP != fmt.Sprintf("ap%d", id) || call.Group != groupName(group) {
					t.Fatal("Go callback differs from actual native linked lists", i, call, kind, id, group)
				}
			}
			// No live CAP exists in this fixture: all eligible Go sends fail.
			// Only compare phase return codes with matching native fault input;
			// the other rows compare traversal order, not different send outcomes.
			if row.AllFailed && !reflect.DeepEqual([]int{got.ModeResult, got.RoamResult}, row.PhaseResults) {
				t.Fatal("foreach error propagation differs from original", got, row.PhaseResults)
			}
		})
	}
}

func TestModeBroadcastSavesSubmitBothPhasesBeforeAnyAPWorker(t *testing.T) {
	m, e := testController(t)
	var aps []cweng.APStatus
	var fakes []*deferredAP
	for i := 0; i < 3; i++ {
		f, ap := newDeferredAP(t, e)
		ap.GeneralCapabilities = []uint32{1 << 25, 0, 1 << 8}
		ap.EntryID = uint32(9 - i)
		aps, fakes = append(aps, ap), append(fakes, f)
	}
	p := defaultV4Mobility()
	p.NetworkMode = 1
	initial := Config{Mobility: &p, Groups: []APGroup{{ID: "later", Name: "Later"}, {ID: "earlier", Name: "Earlier"}}}
	initial.APProfiles = []APProfile{{AP: aps[2].ID, Group: "later"}, {AP: aps[0].ID, Group: "earlier"}, {AP: aps[1].ID, Group: "later"}}
	m.mu.Lock()
	for _, ap := range aps {
		m.known[ap.ID] = ap
	}
	m.config = initial
	m.syncAPTraversalLocked(initial, true)
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, fakes[2])
	m.mu.Lock()
	next := m.config
	compatible := *next.Mobility
	compatible.NetworkMode = 2
	next.Mobility = &compatible
	err := m.persistConfigLocked(next, managementAPEvent)
	broadcast := m.modeBroadcast
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	first := waitMasterRFPacket(t, entered)
	if broadcast == nil || broadcast.Result != 0 || len(broadcast.Calls) != 6 {
		t.Fatal("save did not finish the native producer", broadcast)
	}
	wantAP := []string{aps[2].ID, aps[1].ID, aps[0].ID, aps[2].ID, aps[1].ID, aps[0].ID}
	var prior uint64
	for i, call := range broadcast.Calls {
		kind := "roaming-mode"
		if i >= 3 {
			kind = "roaming"
		}
		if call.AP != wantAP[i] || call.Kind != kind || call.CommandID <= prior {
			t.Fatal("cross-AP phase/order did not reach the actual engine queues", broadcast.Calls)
		}
		prior = call.CommandID
	}
	releaseRFResult(t, fakes[2], first, 0)
	for _, ap := range aps {
		checksumReceiptBarrier(t, m, ap)
	}
	for _, f := range fakes {
		if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x9d, 0x57}) {
			t.Fatal("save depended on workers or mixed in master controls", got)
		}
	}
}

func TestModeBroadcastEnteringOneStartsACSAfterBothPhasesDespiteQueueFailure(t *testing.T) {
	m, _, ap, cfg := runtimeControlFixture(t)
	ap.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
	m.mu.Lock()
	m.known[ap.ID] = ap
	compatible := *cfg.Mobility
	compatible.NetworkMode = 2
	cfg.Mobility = &compatible
	m.config = cfg
	next := cfg
	p := *next.Mobility
	p.NetworkMode = 1
	next.Mobility = &p
	err := m.persistConfigLocked(next, managementAPEvent)
	broadcast := m.modeBroadcast
	state, deadline, pending := m.highPerformance.State, m.highPerformance.Deadline, m.highPerformance.PendingScan
	m.mu.Unlock()
	t.Cleanup(func() { m.mu.Lock(); defer m.mu.Unlock(); m.highPerformance.resetCollection() })
	if err != nil || broadcast == nil || broadcast.Result != 0 || broadcast.Failures != 2 || len(broadcast.Calls) != 2 {
		t.Fatal("native global producer failed on per-AP callback1", err, broadcast)
	}
	if state != "collecting" || deadline.IsZero() || pending {
		t.Fatal("ACS waited for a worker or AP result after successful native global return", state, deadline, pending)
	}
}

func TestModeBroadcastRapidABAPreservesEachImmutablePhaseAndReceipt(t *testing.T) {
	m, f, ap, cfg := runtimeControlFixture(t)
	m.mu.Lock()
	start := *cfg.Mobility
	start.NetworkMode = 1
	m.config.Mobility = &start
	m.mu.Unlock()
	entered, _ := holdInterleaveACK(t, f)
	var events []*modeBroadcast
	for _, mode := range []int{2, 1, 2} {
		m.mu.Lock()
		next := m.config
		p := *next.Mobility
		p.NetworkMode = mode
		next.Mobility = &p
		err := m.persistConfigLocked(next, managementAPEvent)
		events = append(events, m.modeBroadcast)
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { m.mu.Lock(); defer m.mu.Unlock(); m.highPerformance.resetCollection() })
	first := waitMasterRFPacket(t, entered)
	if events[0] == events[2] || events[0].Mode != 2 || events[1].Mode != 1 || events[2].Mode != 2 {
		t.Fatal("rapid mode changes coalesced native producer calls", events)
	}
	releaseRFResult(t, f, first, 1)
	checksumReceiptBarrier(t, m, ap)
	if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x9d, 0x57, 0x9d, 0x57, 0x9d, 0x57}) {
		t.Fatal("ABA lost a phase or replayed an old master", got)
	}
	m.mu.Lock()
	state := m.status[ap.ID+"/roaming-mode"]
	m.mu.Unlock()
	if state.State != "acknowledged" {
		t.Fatal("old rejection overwrote the newest identical mode command", state)
	}
}

func TestModeBroadcastNewConnectionDoesNotInheritOldReceipt(t *testing.T) {
	m, f, ap, _ := runtimeControlFixture(t)
	entered, _ := holdInterleaveACK(t, f)
	m.mu.Lock()
	m.broadcastModeChangeLocked()
	old := m.runtimeControls[ap.ID+"/roaming-mode"]
	m.mu.Unlock()
	first := waitMasterRFPacket(t, entered)
	reconnected := ap
	reconnected.ConnectedAt = ap.ConnectedAt.Add(time.Hour)
	m.mu.Lock()
	m.clearAPSessionLocked(ap.ID, ap.ConnectedAt)
	m.known[ap.ID] = reconnected
	m.broadcastModeChangeLocked()
	newFlight := m.runtimeControls[ap.ID+"/roaming-mode"]
	m.mu.Unlock()
	releaseRFResult(t, f, first, 0)
	checksumReceiptBarrier(t, m, ap)
	m.mu.Lock()
	state := m.status[ap.ID+"/roaming-mode"]
	m.mu.Unlock()
	if old == newFlight || state.State != "blocked" {
		t.Fatal("old connection's receipt satisfied the new CAP snapshot", state)
	}
}

func TestAPTraversalReconnectDeleteAndGroupCreationKeepNativeListPositions(t *testing.T) {
	m, _ := testController(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg := Config{Groups: []APGroup{{ID: "a"}, {ID: "b"}}, APProfiles: []APProfile{{AP: "one", Group: "a"}, {AP: "two", Group: "a"}, {AP: "three", Group: "a"}}}
	m.known = map[string]cweng.APStatus{"one": {ID: "one", EntryID: 1}, "two": {ID: "two", EntryID: 2}, "three": {ID: "three", EntryID: 3}}
	m.syncAPTraversalLocked(cfg, true)
	cfg.APProfiles[0].Group = "b"
	m.syncAPTraversalLocked(cfg, false)
	cfg.APProfiles[0].Group = "a"
	m.syncAPTraversalLocked(cfg, false)
	ap := m.known["two"]
	ap.ConnectedAt = time.Now()
	m.known["two"] = ap
	m.syncAPTraversalLocked(cfg, false)
	if !reflect.DeepEqual(m.apTraversal.Members["a"], []string{"two", "three", "one"}) {
		t.Fatal("reconnect reordered a persistent AP entry", m.apTraversal)
	}
	m.forgetAPTraversalLocked("two") // Explicit DB deletion, then recreation with the same slot/MAC.
	m.syncAPTraversalLocked(cfg, false)
	if !reflect.DeepEqual(m.apTraversal.Members["a"], []string{"three", "one", "two"}) {
		t.Fatal("recreated entry inherited deleted list position", m.apTraversal)
	}
	cfg.Groups = []APGroup{{ID: "new"}, {ID: "a"}}
	m.syncAPTraversalLocked(cfg, false)
	if !reflect.DeepEqual(m.apTraversal.Groups, []string{"", "a", "new"}) {
		t.Fatal("editing the document reordered existing DB groups", m.apTraversal.Groups)
	}
}

func TestRoamMasterModeGateMatchesOriginalV4AndV6(t *testing.T) {
	b, err := os.ReadFile("../../docs/native-roam-master-mode-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			Version            string
			Configured, Actual int
			Sends              bool `json:"sends9d"`
		}
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 12 {
		t.Fatal("missing native master entry gates", err)
	}
	for _, row := range evidence.Rows {
		// V6's shipped Web/migration fixes configured mode2. Its retained
		//0/1 code is reference evidence, not another Go V6 configuration API.
		if row.Version == "v6" && row.Configured != 2 {
			continue
		}
		p := defaultV4Mobility()
		if row.Version == "v6" {
			p = defaultMobility()
		}
		p.NetworkMode, p.CurrentMode = row.Configured, row.Actual
		p.Silence = &RoamSilence{Count: 7, Seconds: 61}
		ap := cweng.APStatus{GeneralCapabilities: []uint32{0, 0, 1 << 8}}
		m := &Manager{}
		if got := m.modeBlockRequiredLocked(ap, Config{Mobility: &p}); got != row.Sends {
			t.Fatal("stored silence data changed the native master callback gate", row, got)
		}
	}
}

func TestCompatibleMasterNeverInfers9DFromImportedSilenceValues(t *testing.T) {
	for _, version := range []string{"v4", "v6"} {
		t.Run(version, func(t *testing.T) {
			m, e := testController(t)
			f, ap := newDeferredAP(t, e)
			ap.GeneralCapabilities = []uint32{1 << 25, 0, 1 << 8}
			p := defaultMobility()
			if version == "v4" {
				p.ModeSource = v4ModeSource
			}
			p.NetworkMode, p.CurrentMode = 2, 2
			p.Silence = &RoamSilence{Count: 7, Seconds: 61}
			m.mu.Lock()
			m.config.Mobility, m.known[ap.ID] = &p, ap
			m.mu.Unlock()
			for range 2 {
				m.masterTimeSyncNeeded(ap)
				m.applyMobility(context.Background(), ap, m.snapshot())
				checksumReceiptBarrier(t, m, ap)
			}
			if got := runtimeControlOrder(f); !reflect.DeepEqual(got, []uint16{0x66, 0x57, 0x66, 0x57}) {
				t.Fatal("compatible master emitted9d outside the global-mode entry", version, got)
			}
		})
	}
}
