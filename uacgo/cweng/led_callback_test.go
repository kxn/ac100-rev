package cweng

import (
	"testing"
	"time"
	"uacgo/capwap"
)

func TestLED38RegisteredEchoCallbackUsesFirstContainerAndRequiresValidLength(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.RegisterAttachHandlers(fixtureIdentity{})
	calls := 0
	e.OnLEDStatus = func(ap string, connection time.Time, status uint32) {
		calls++
		if ap != sessionID(s) || !connection.Equal(s.Created) || status != 1 {
			t.Error("LED callback lost AP epoch/value", ap, connection, status)
		}
	}
	for _, elements := range [][]capwap.Element{nil, {vendorElement(0x38, []byte{1}), vendorElement(0x38, []byte{0, 0, 0, 1})}, {vendorElement(0x38, []byte{0, 0, 0, 1})}} {
		req, _ := capwap.NewParsedPacket(13)
		req.Elements = elements
		rsp, _ := capwap.NewParsedPacket(14)
		e.reg.handleMsg(&Ctx{Session: s}, 13, req, rsp)
	}
	if calls != 1 {
		t.Fatal("LED callback consumed absent/malformed/later element", calls)
	}
}

func TestLEDAPReleaseDefersNotificationsAndPreservesOtherEpochs(t *testing.T) {
	table := NewClientTable()
	epoch := time.Now().Add(-time.Hour)
	now := time.Now()
	table.APState("one", epoch, true, epoch)
	table.APState("two", epoch, true, epoch)
	for i, ap := range []string{"one", "one", "two"} {
		table.StationEvent(ClientEvent{MAC: [6]byte{2, byte(i + 1)}, APID: ap, Connection: epoch, RadioID: uint8(i%2 + 1), WLANID: 1, Kind: "associate", Seen: now})
	}
	// A backward host clock step must not leave future-timestamped rows
	// behind: native event6 frees every station in the current AP epoch.
	table.StationEvent(ClientEvent{MAC: [6]byte{2, 9}, APID: "one", Connection: epoch, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now.Add(time.Hour)})
	notifications, releases := 0, 0
	table.OnTransition = func(event ClientTransition) {
		if event.Kind == "disconnected" {
			notifications++
			if count, _ := table.RadioCount("one", event.Radio); count != 0 {
				t.Error("notification preceded DB deletion")
			}
		}
	}
	table.OnRelease = func(ClientEvent) { releases++ }
	events, notify := table.DisableAPDeferred("one", epoch, now.Add(time.Second))
	if notifications != 0 || len(events) != 3 {
		t.Fatal("AP event did not synchronously detach/defer", events, notifications)
	}
	if count, _ := table.RadioCount("two", 1); count != 1 {
		t.Fatal("another AP was detached")
	}
	notify()
	if notifications != 3 || releases != 0 {
		t.Fatal("LED event invented a station-delete callback", notifications, releases)
	}
	newEpoch := epoch.Add(time.Minute)
	table.APState("one", newEpoch, true, now)
	table.StationEvent(ClientEvent{MAC: [6]byte{2, 8}, APID: "one", Connection: newEpoch, RadioID: 1, WLANID: 1, Kind: "associate", Seen: now})
	events, notify = table.DisableAPDeferred("one", epoch, now.Add(2*time.Second))
	notify()
	if len(events) != 0 {
		t.Fatal("old LED event deleted new connection's station")
	}
}
