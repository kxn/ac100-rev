package mobility

import (
	"testing"
	"time"
)

func TestPMKLookupStatusesAndAssocTimersFollowFirmware(t *testing.T) {
	var c PMKCache
	now := time.Unix(10000, 0)
	c.Start(now)
	mac := MAC{2, 1, 2, 3, 4, 5}
	if _, status := c.Lookup(mac, "", now); status != 1 {
		t.Fatal(status)
	}
	p := PMK{Service: "office", AP: "ap-a", Key: [32]byte{1}, Name: [16]byte{2}}
	c.Inform(mac, p, now)
	for service, want := range map[string]uint8{"": 2, "other": 1, "office": 0} {
		if _, got := c.Lookup(mac, service, now); got != want {
			t.Fatal(service, got)
		}
	}
	c.Disconnect(mac, now.Add(10*time.Second))
	// Expires at70, but the minute sweeper at60 cannot delete it yet.
	c.Tick(now.Add(60 * time.Second))
	if got, status := c.Lookup(mac, "office", now.Add(80*time.Second)); status != 0 || got != p {
		t.Fatal(status, got)
	}
	// Same service clears expiretime (wsta_roam_db_pmk_expiretime_set(mac, 0)).
	c.Associate(mac, "office", "ap-a", now.Add(80*time.Second))
	if _, status := c.Lookup(mac, "office", now.Add(120*time.Second)); status != 0 {
		t.Fatal("same-AP association did not clear expiry")
	}
	// Roaming across APs emits disassociation then association. The same
	// service cancels deletion even when the AP differs from the key source.
	c.Disconnect(mac, now.Add(120*time.Second))
	c.Associate(mac, "office", "ap-b", now.Add(120*time.Second))
	if _, status := c.Lookup(mac, "office", now.Add(240*time.Second)); status != 0 {
		t.Fatal("same-service roaming expired the PMK")
	}
	// A fresh key then disconnect expires on the next sweeper run.
	c.Inform(mac, p, now.Add(240*time.Second))
	c.Disconnect(mac, now.Add(241*time.Second))
	c.Tick(now.Add(300 * time.Second))
	if _, status := c.Lookup(mac, "office", now.Add(360*time.Second)); status != 1 {
		t.Fatal("disconnected key did not expire")
	}
}

func TestPMKDifferentServiceKeepsDisassociationExpiry(t *testing.T) {
	var c PMKCache
	now := time.Unix(10000, 0)
	c.Start(now)
	mac := MAC{2, 1, 2, 3, 4, 5}
	c.Inform(mac, PMK{Service: "office", AP: "ap-a"}, now)
	c.Disconnect(mac, now.Add(time.Second))
	c.Associate(mac, "guest", "ap-b", now.Add(time.Second))
	if _, status := c.Lookup(mac, "guest", now.Add(60*time.Second)); status != 1 {
		t.Fatal(status)
	}
	if _, status := c.Lookup(mac, "office", now.Add(60*time.Second)); status != 0 {
		t.Fatal("deleted before the next minute sweep", status)
	}
	if _, status := c.Lookup(mac, "office", now.Add(120*time.Second)); status != 1 {
		t.Fatal("cross-service key never expired", status)
	}
}
