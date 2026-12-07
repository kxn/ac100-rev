package cweng

import (
	"testing"
	"time"
)

func TestStandbyFallbackUses245SecondJoinAgeAndRefreshesOnReconnect(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.GeneralCapabilities = []uint32{16}
	resync := 0
	e.OnConfigurationResync = func(APStatus) { resync++ }
	start := time.Now()
	e.addStandbyAP(s, start)
	sweep := func(now time.Time) {
		t.Helper()
		e.multiMu.Lock()
		g := e.standbyGeneration
		if e.standbyTimer != nil {
			e.standbyTimer.Stop()
		}
		e.multiMu.Unlock()
		e.sweepStandbyAPs(now, g)
	}
	sweep(start.Add(245 * time.Second))
	if s.multiLink == 1 || resync != 0 {
		t.Fatal("fallback fired at/before245s")
	}
	e.addStandbyAP(s, start.Add(240*time.Second))
	sweep(start.Add(246 * time.Second))
	if s.multiLink == 1 {
		t.Fatal("reconnect did not refresh standby age")
	}
	sweep(start.Add(486 * time.Second))
	if !s.multiLinkSet || s.multiLink != 1 || resync != 1 {
		t.Fatal("expired standby did not resync as master", s.multiLink, resync)
	}
	e.multiMu.Lock()
	n := len(e.standby)
	e.multiMu.Unlock()
	if n != 0 {
		t.Fatal("master retained in standby list")
	}
}

func TestStandbyMasterRemovalAndShutdownInvalidateOldSweep(t *testing.T) {
	e, s, _ := requestTestSession(t)
	e.addStandbyAP(s, time.Now().Add(-time.Hour))
	e.multiMu.Lock()
	generation := e.standbyGeneration
	e.multiMu.Unlock()
	e.removeStandbyAP(s.statusLocked())
	e.sweepStandbyAPs(time.Now(), generation)
	if s.multiLink == 1 {
		t.Fatal("removed master candidate was promoted")
	}
	e.addStandbyAP(s, time.Now().Add(-time.Hour))
	e.multiMu.Lock()
	generation = e.standbyGeneration
	e.multiMu.Unlock()
	e.Close()
	e.sweepStandbyAPs(time.Now(), generation)
	e.multiMu.Lock()
	n, timer := len(e.standby), e.standbyTimer
	e.multiMu.Unlock()
	if n != 0 || timer != nil {
		t.Fatal("shutdown restarted standby timer")
	}
}
