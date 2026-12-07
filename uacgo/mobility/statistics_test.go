package mobility

import (
	"testing"
	"time"
)

func TestStatisticsFirmwareBoundaries(t *testing.T) {
	if got := SupportWord(0xabcd0932, 0x12340741); got != 0x12340942 {
		t.Fatalf("component maximum %08x", got)
	}
	var caps StationCapabilities
	if caps.PHY(1) != DefaultStationPHY(1) {
		t.Fatal("missing band defaults")
	}
	caps.Observe(0, 0x0731, 1)
	caps.Observe(1, 0x0942, 5)
	caps.Observe(1, 0x0721, 0)
	if p := caps.PHY(1); p.NSS != 2 || p.Mode != 4 || p.Bandwidth != 3 || p.MCS != 9 {
		t.Fatal(p)
	}
	var s RSSINeighbors
	mac := MAC{2, 1}
	now := time.Unix(1000, 0)
	age := NeighborAge(60)
	for i := uint8(1); i <= 12; i++ {
		s.Update(mac, RSSINeighbor{AP: "a", Radio: i, RSSI: -70, At: now}, age)
	}
	s.Update(mac, RSSINeighbor{AP: "b", Radio: 1, RSSI: -71, At: now}, age)
	if len(s.Get(mac, now, age)) != 12 || s.Get(mac, now, age)[0].AP != "a" {
		t.Fatal("weak newcomer displaced entry")
	}
	s.Update(mac, RSSINeighbor{AP: "b", Radio: 1, RSSI: -70, At: now}, age)
	if s.Get(mac, now, age)[0].AP != "b" {
		t.Fatal("equal newcomer rejected")
	}
	if len(s.Get(mac, now.Add(age), age)) != 0 {
		t.Fatal("boundary age")
	}
	s.Update(mac, RSSINeighbor{AP: "c", Radio: 1, RSSI: -90, At: now.Add(age)}, age)
	if len(s.Get(mac, now.Add(age), age)) != 1 {
		t.Fatal("expired slot not replaced")
	}
}

// A packet between actual timer callbacks must not invent an extra sweep.
// When a timer is delayed, its callback instead uses its actual current time.
func TestTimerCatchupDoesNotInventImmediateExpiry(t *testing.T) {
	start := time.Unix(10000, 0)
	mac := MAC{2, 1}
	var b Balance
	b.Start(start)
	b.Probe(mac, "b", start.Add(100*time.Second))
	aps := map[string]APCount{"a": {Online: true, Clients: 5}, "b": {Online: true}}
	b.Tick(start.Add(900 * time.Second))
	if b.Admit(mac, "a", BalanceRule{Clients: 2, Difference: 2, MaxFailures: 2}, aps, start.Add(1001*time.Second)) {
		t.Fatal("900s cleanup swept at packet time1001 instead of timer900")
	}
	if !b.Admit(mac, "a", BalanceRule{Clients: 2, Difference: 2, MaxFailures: 2}, aps, start.Add(1200*time.Second)) {
		t.Fatal("1200s sweep did not expire probe")
	}
	var cache PMKCache
	cache.Start(start)
	cache.Inform(mac, PMK{Service: "s"}, start)
	cache.Disconnect(mac, start.Add(59*time.Second))
	cache.Tick(start.Add(60 * time.Second))
	if _, code := cache.Lookup(mac, "s", start.Add(119*time.Second)); code != 0 {
		t.Fatal("PMK deleted before120s timer")
	}
	if _, code := cache.Lookup(mac, "s", start.Add(120*time.Second)); code != 1 {
		t.Fatal("PMK not deleted at120s timer")
	}
}

func TestFirmwareStationStatisticsRetainedUntil905SecondMinuteSweep(t *testing.T) {
	var db StationDB
	start := time.Unix(20000, 0)
	mac := MAC{2, 9}
	db.Start(start)
	db.Associate(mac, start)
	db.Observe(mac, 1, 0x942, 5)
	db.Disconnect(mac, start)
	db.Tick(start.Add(900 * time.Second))
	db.Tick(start.Add(905 * time.Second))
	if e := db.entries[mac]; e == nil || !e.Capabilities.Ready[1] {
		t.Fatal("entry deleted at905 rather than next60-second sweep960")
	}
	db.Associate(mac, start.Add(920*time.Second))
	db.Tick(start.Add(960 * time.Second))
	if e := db.entries[mac]; e == nil || !e.Capabilities.Ready[1] {
		t.Fatal("reassociation did not cancel retention timer")
	}
	db.Disconnect(mac, start.Add(1000*time.Second))
	db.Tick(start.Add(1920 * time.Second))
	if db.Capabilities(mac).Ready[1] {
		t.Fatal("expired statistics survived the source sweep")
	}
}

func TestFourRoundOneStatisticsRetentionDoesNotResurrectReadiness(t *testing.T) {
	var db StationDB
	now := time.Unix(20000, 0)
	mac := MAC{2, 9}
	db.Start(now)
	db.AssociateAt(mac, "a", now)
	db.Observe(mac, 1, 0x942, 5)
	if db.Capabilities(mac).Word[1] != 0x942 {
		t.Fatal("fresh report unavailable")
	}
	db.Disconnect(mac, now.Add(time.Second))
	db.AssociateAt(mac, "b", now.Add(2*time.Second))
	if db.Capabilities(mac).Ready[1] {
		t.Fatal("association resurrected retained PHY without a fresh52")
	}
	db.Tick(now.Add(960 * time.Second))
	if e := db.entries[mac]; e == nil || e.Capabilities.Word[1] != 0x942 {
		t.Fatal("retained facts were cleared instead of readiness")
	}
	db.Observe(mac, 1, 0x711, 0)
	if c := db.Capabilities(mac); !c.Ready[1] || c.Word[1] != 0x942 || c.Width[1] != 5 {
		t.Fatal("fresh52 lost accumulated capabilities", c)
	}
}

func TestFourRoundTwoDelayedSweepsUseActualExecutionTime(t *testing.T) {
	now := time.Unix(20000, 0)
	mac := MAC{2, 9}
	var pmk PMKCache
	pmk.Start(now)
	pmk.Inform(mac, PMK{Service: "s"}, now)
	pmk.Disconnect(mac, now.Add(10*time.Second))
	pmk.Tick(now.Add(75 * time.Second))
	if _, code := pmk.Lookup(mac, "s", now.Add(75*time.Second)); code != 1 {
		t.Fatal("delayed PMK sweep used nominal60 instead of actual75")
	}
	var stats StationDB
	stats.Start(now)
	stats.Associate(mac, now)
	stats.Disconnect(mac, now)
	stats.Tick(now.Add(910 * time.Second))
	if stats.entries[mac] != nil {
		t.Fatal("delayed statistics sweep used nominal900 instead of actual910")
	}
	var balance Balance
	balance.Start(now)
	balance.Probe(mac, "a", now.Add(100*time.Second))
	balance.Tick(now.Add(1001 * time.Second))
	if balance.stations[mac] != nil {
		t.Fatal("delayed balance sweep retained a discovery older than900s")
	}
	// Source callbacks re-arm from completion; they do not catch up on a
	// fixed startup grid after a delayed invocation.
	pmk.Inform(mac, PMK{Service: "s"}, now.Add(75*time.Second))
	pmk.Disconnect(mac, now.Add(76*time.Second))
	pmk.Tick(now.Add(135 * time.Second))
	if _, code := pmk.Lookup(mac, "s", now.Add(136*time.Second)); code != 0 {
		t.Fatal("between-callback lookup deleted a key immediately", code)
	}
	pmk.Tick(now.Add(195 * time.Second))
	if _, code := pmk.Lookup(mac, "s", now.Add(195*time.Second)); code != 1 {
		t.Fatal("next actual sweep failed to delete key", code)
	}
}
