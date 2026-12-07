package admin

import (
	"encoding/json"
	"os"
	"testing"
	"time"
	"uacgo/cweng"
)

func modelJoinRoleAP(role uint8) cweng.APStatus {
	ap := creationWLANAP("02:00:00:00:00:81")
	ap.MeshDevice = role != 0
	if role == 3 || role == 5 || role == 6 {
		ap.ProductType = 1
	} else if role == 2 || role == 8 {
		ap.ProductType = 3
	} else if role == 7 {
		ap.ProductType = 2
	}
	ap.Encapsulated = role == 5
	if nativeWLANChildRole(role) {
		ap.MeshParent = "02:00:00:00:00:82"
	}
	return ap
}

func TestModelJoinEventMatchesOriginalJoinInstructions(t *testing.T) {
	b, err := os.ReadFile("../../docs/wserv-model-join-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Rows []struct {
			OldRole       uint8 `json:"old_role"`
			NewRole       uint8 `json:"new_role"`
			Changed       bool  `json:"model_changed"`
			LookupFailure bool  `json:"lookup_failure"`
			AliasMatch    bool  `json:"alias_match"`
			Event         bool  `json:"model_event"`
		} `json:"joins"`
	}
	if err = json.Unmarshal(b, &evidence); err != nil || len(evidence.Rows) != 144 {
		t.Fatal("original Join cases missing", err)
	}
	checked := 0
	for _, row := range evidence.Rows {
		// This predicate is downstream of accepted model resolution. The
		// native rejection/alias branches are evidence, not a Go APDB oracle.
		if row.LookupFailure || row.Changed && !row.AliasMatch {
			continue
		}
		old, ap := modelJoinRoleAP(row.OldRole), modelJoinRoleAP(row.NewRole)
		old.ModelID, ap.ModelID = 222, 222
		if row.Changed {
			ap.ModelID = 333
		}
		if got := wlanModelJoinEvent(old, ap); got != row.Event {
			t.Fatal(row, got)
		}
		checked++
	}
	if checked != 54 {
		t.Fatal("accepted Join coverage changed", checked)
	}
}

func TestModelJoinUsesOldRoleBeforePublishingNewRole(t *testing.T) {
	m, root, child, _ := refreshFixture(t)
	setAPWLANRows(&m.config, child, map[uint8][]wlanCopySlot{1: {{"b", 111}, {}, {"a", 77}}, 2: {{"b", 111}, {}, {"a", 77}}})
	ap := m.known[child]
	ap.ModelID++
	ap.Encapsulated = false
	if roamingRole(ap) != 6 || ap.MeshParent != root {
		t.Fatal("fixture must convert role5 to role6 without changing CAP")
	}
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(m.config.Services[0], child, 1) != 2 {
		t.Fatal("used final role6 ordinary slots instead of the intermediate role5 prefix")
	}
	if _, v := binding(m.config.Services[0], child, 1); v != 0 {
		t.Fatal("new role5 common-prefix row did not receive VLAN0", v)
	}
	if _, v := binding(m.config.Services[1], child, 1); v != 111 {
		t.Fatal("matching prefix lost its previous VLAN", v)
	}
	version := m.config.Version
	m.observeAPState(ap)
	if requestedWLAN(m.config.Services[0], child, 1) != 2 || m.config.Version != version {
		t.Fatal("final state publication overwrote/replayed the intermediate binding result")
	}
}

func TestModelJoinPrecedesChangedCAPAndRemovesOldDisabledRows(t *testing.T) {
	m, root, child, _ := refreshFixture(t)
	newParent := "02:00:00:00:00:91"
	parent := m.known[root]
	parent.ID, parent.MAC = newParent, newParent
	m.known[newParent] = parent
	m.config.Services = append(m.config.Services, Service{ID: "d", SSID: "Disabled", Security: "open", Enabled: false, Radios: RadioList{1, 2}})
	setAPWLANRows(&m.config, child, map[uint8][]wlanCopySlot{1: {{"b", 10}, {"d", 90}, {"a", 20}}, 2: {}})
	setAPWLANRows(&m.config, newParent, map[uint8][]wlanCopySlot{1: {{"b", 40}, {"d", 90}, {"a", 30}}, 2: {}})
	ap := m.known[child]
	ap.ModelID++
	ap.Encapsulated, ap.MeshParent = false, newParent
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(m.config.Services[0], child, 1) != 3 {
		t.Fatal("new CAP callback did not run after the old-role model callback")
	}
	if _, vlan := binding(m.config.Services[0], child, 1); vlan != 30 {
		t.Fatal("model callback was applied after the new CAP", vlan)
	}
	// Ordinary sync preserves an identical disabled row. The earlier role5
	// model callback must clear this row first, so it cannot survive by match.
	if requestedWLAN(m.config.Services[2], child, 1) != 0 {
		t.Fatal("skipping the intermediate role5 callback retained a disabled service")
	}
}

func TestModelJoinSaveFailureDoesNotPublishPartialPrefix(t *testing.T) {
	m, _, child, _ := refreshFixture(t)
	setAPWLANRows(&m.config, child, map[uint8][]wlanCopySlot{1: {{"b", 10}, {}, {"a", 77}}, 2: {}})
	ap := m.known[child]
	ap.ModelID++
	ap.Encapsulated = false
	path := m.path
	m.path = t.TempDir()
	if err := m.registerAPJoin(ap, false); err == nil {
		t.Fatal("expected durable save failure")
	}
	if requestedWLAN(m.config.Services[0], child, 1) != 3 {
		t.Fatal("failed Join published an intermediate prefix")
	}
	m.path = path
	if err := m.registerAPJoin(ap, false); err != nil {
		t.Fatal(err)
	}
	if requestedWLAN(m.config.Services[0], child, 1) != 2 {
		t.Fatal("accepted retry did not execute the model callback")
	}
}

func TestModelJoinSkipsOtherRolesSameModelAndStaleOrUnknownCAP(t *testing.T) {
	m, _, child, _ := refreshFixture(t)
	old := m.known[child]
	ap := old
	ap.Encapsulated = false
	if wlanModelJoinEvent(old, ap) {
		t.Fatal("same-model role change emitted a model callback")
	}
	ap.ModelID++
	old.Encapsulated = false
	if wlanModelJoinEvent(old, ap) {
		t.Fatal("ordinary model change emitted the role5 Join callback")
	}
	old = m.known[child]
	old.ConnectedAt = time.Now()
	ap.ConnectedAt = old.ConnectedAt.Add(-time.Second)
	if wlanModelJoinEvent(old, ap) {
		t.Fatal("old session emitted a model callback")
	}
	ap.ConnectedAt = old.ConnectedAt.Add(time.Second)
	old.MeshParent = "unknown"
	before, _ := json.Marshal(m.config.Services)
	next := m.config
	if m.refreshModelJoinWLANsLocked(&next, old, ap) {
		t.Fatal("missing parent produced guessed model bindings")
	}
	after, _ := json.Marshal(next.Services)
	if string(before) != string(after) {
		t.Fatal("ignored native copy failure mutated the binding DB")
	}
}
