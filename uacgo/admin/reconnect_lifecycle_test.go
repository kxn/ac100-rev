package admin

import (
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

func TestReconnectSnapshotCannotUndoNewerLifecycle(t *testing.T) {
	for _, missing := range []bool{false, true} {
		m, _ := testController(t)
		old := cweng.APStatus{ID: "a", Online: true, State: "RUN", ConnectedAt: time.Now().Add(-time.Minute), GeneralCapabilities: []uint32{1 << 4}, MultiLink: 1, MultiLinkSet: true}
		m.observeAPState(old)
		m.mu.Lock()
		revisions := m.apStateSnapshotLocked()
		m.mu.Unlock()
		current := old
		current.ConnectedAt = time.Now()
		m.observeAPState(current)
		m.mu.Lock()
		key := configurationKey("new configuration", current.ConnectedAt)
		m.applied["a/radio:1"] = key
		snapshot := []cweng.APStatus{old}
		if missing {
			snapshot = nil
		}
		notices := m.mergeAPSnapshotLocked(snapshot, revisions)
		got, applied := m.known["a"], m.applied["a/radio:1"]
		m.mu.Unlock()
		if !got.Online || got.ConnectedAt != current.ConnectedAt || applied != key || len(notices) != 0 {
			t.Fatal("stale poll regressed reconnected AP", missing, got, applied, notices)
		}
	}
}

func TestReconnectSnapshotPreservesSameEpochMasterSwitch(t *testing.T) {
	m, _ := testController(t)
	ap := cweng.APStatus{ID: "a", Online: true, State: "RUN", ConnectedAt: time.Now(), GeneralCapabilities: []uint32{1 << 4}, MultiLink: 0, MultiLinkSet: true}
	m.observeAPState(ap)
	for _, link := range []uint32{1, 0, 1} {
		prior := ap
		m.mu.Lock()
		revisions := m.apStateSnapshotLocked()
		m.mu.Unlock()
		ap.MultiLink = link
		m.observeAPState(ap)
		m.mu.Lock()
		m.mergeAPSnapshotLocked([]cweng.APStatus{prior}, revisions)
		got := m.known[ap.ID]
		m.mu.Unlock()
		if got.MultiLink != link {
			t.Fatal("poll undid master/standby callback", link, got.MultiLink)
		}
	}
}

func TestReconnectDelayedOfflineNotificationCannotReleaseNewMasterClients(t *testing.T) {
	m, _ := testController(t)
	now := time.Now()
	ap := cweng.APStatus{ID: "a", Online: true, State: "RUN", ConnectedAt: now, GeneralCapabilities: []uint32{1 << 4}, MultiLink: 0, MultiLinkSet: true}
	m.observeAPState(ap)
	m.mu.Lock()
	staleRevision := m.apStateRevisions[ap.ID]
	m.mu.Unlock()
	standby := ap
	ap.MultiLink = 1
	m.observeAPState(ap)
	mac := [6]byte{2, 1, 2, 3, 4, 5}
	m.clients.StationEvent(cweng.ClientEvent{APID: ap.ID, Connection: now, MAC: mac, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
	// Simulate a callback delayed between Manager unlock and ClientTable lock.
	m.notifyClientAPState(standby, staleRevision)
	if count, _ := m.clients.RadioCount(ap.ID, 1); count != 1 {
		t.Fatal("old same-epoch callback removed fresh association", count)
	}
}

func TestReconnectInventoryFallbackUsesClientLeaveCallback(t *testing.T) {
	for _, kind := range []string{"missing", "offline", "standby"} {
		t.Run(kind, func(t *testing.T) {
			m, _ := testController(t)
			now := time.Now()
			ap := cweng.APStatus{ID: "a", Online: true, State: "RUN", ConnectedAt: now, GeneralCapabilities: []uint32{1 << 4}, MultiLink: 1, MultiLinkSet: true}
			m.observeAPState(ap)
			mac := [6]byte{2, 1, 2, 3, 4, 5}
			m.clients.StationEvent(cweng.ClientEvent{APID: ap.ID, Connection: now, MAC: mac, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
			var live []cweng.APStatus
			if kind != "missing" {
				next := ap
				if kind == "offline" {
					next.Online = false
				} else {
					next.MultiLink = 0
				}
				live = []cweng.APStatus{next}
			}
			m.mu.Lock()
			notifications := m.mergeAPSnapshotLocked(live, m.apStateSnapshotLocked())
			m.mu.Unlock()
			if len(notifications) != 1 {
				t.Fatal(notifications)
			}
			for _, n := range notifications {
				m.notifyClientAPState(n.AP, n.Revision)
			}
			if count, _ := m.clients.RadioCount(ap.ID, 1); count != 0 {
				t.Fatal("poll only changed UI/PMK, station remained associated", count)
			}
			if events := m.clients.Transitions(0); events[len(events)-1].Kind != "disconnected" {
				t.Fatal(events)
			}
		})
	}
}

func TestReconnectSnapshotCannotRevertDriverChannelObservation(t *testing.T) {
	m, _, ap, _, _ := rssiRoamingFixture(t)
	ap.RadioStatus = []cweng.RadioStatus{{Radio: 2, Channel: 36, Power: 18}}
	m.known[ap.ID] = ap
	m.mu.Lock()
	revisions := m.apStateSnapshotLocked()
	m.mu.Unlock()
	m.observeHighPerformanceRadio(ap.ID, ap.ConnectedAt, cweng.RadioStatus{Radio: 2, Channel: 44, Power: 20})
	// Existing UI/policy snapshots also own immutable slices: updating the
	// callback's known state cannot change a reader's original observation.
	if ap.RadioStatus[0].Channel != 36 {
		t.Fatal("callback mutated an exported snapshot")
	}
	m.mu.Lock()
	m.mergeAPSnapshotLocked([]cweng.APStatus{ap}, revisions)
	got := m.known[ap.ID].RadioStatus[0]
	m.mu.Unlock()
	if got.Channel != 44 || got.Power != 20 {
		t.Fatal("poll restored a pre-callback channel", got)
	}
}

func TestReconnectStatisticsCallbacksKeepSnapshotsImmutable(t *testing.T) {
	for _, kind := range []string{"ap-statistics", "rssi-statistics", "roam-trigger"} {
		t.Run(kind, func(t *testing.T) {
			m, _, ap, _, _ := rssiRoamingFixture(t)
			m.mu.Lock()
			revisions := m.apStateSnapshotLocked()
			m.mu.Unlock()
			switch kind {
			case "ap-statistics":
				m.observeAPStatistics(ap.ID, ap.ConnectedAt, capwap.PrivApStatistics{Radios: []capwap.APRadioStatistics{{Radio: 2, ChannelLoad: 61}}})
			case "rssi-statistics":
				m.observeRSSIStatistics(ap.ID, ap.ConnectedAt, capwap.PrivRssiStatistics{ChannelLoad: [8]uint8{0, 61}})
			case "roam-trigger":
				m.queueRoaming(ap.ID, ap.ConnectedAt, capwap.PrivRoamingTrigger{Radio: 2, ChannelLoad: 61})
			}
			if ap.RadioStatistics[1].ChannelLoad != 0 {
				t.Fatal("callback mutated previous reader's statistics")
			}
			m.mu.Lock()
			m.mergeAPSnapshotLocked([]cweng.APStatus{ap}, revisions)
			got := m.known[ap.ID].RadioStatistics[1].ChannelLoad
			m.mu.Unlock()
			if got != 61 {
				t.Fatal("poll overwrote fresh callback statistics", got)
			}
		})
	}
}
