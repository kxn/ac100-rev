package cweng

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestMeshTemporaryRoamingRetriggerCannotBeOvertakenByExpiredRestore(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:01"
	s.apEntry.MeshDevice = true
	s.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	e.rememberMeshAP(s.statusLocked(), false)
	e.MeshAutoSwitch = func() bool { return false }
	e.startMeshTemporaryRoaming(s.apEntry.MAC)
	p := <-sent
	ackQueued(t, e, s, p)
	e.meshMu.Lock()
	generation := e.meshRoamGeneration[s.apEntry.MAC]
	e.meshRoamTimers[s.apEntry.MAC].Stop()
	e.meshMu.Unlock()
	entered, resume, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	e.MeshAutoSwitch = func() bool {
		if calls.Add(1) == 1 {
			close(entered)
			<-resume
		}
		return false
	}
	go func() { defer close(finished); e.finishMeshTemporaryRoaming(s.apEntry.MAC, generation) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("old callback did not enter")
	}
	e.startMeshTemporaryRoaming(s.apEntry.MAC)
	select {
	case p = <-sent:
		ackQueued(t, e, s, p)
	case <-time.After(time.Second):
		close(resume)
		t.Fatal("new window not queued")
	}
	close(resume)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("expired callback deadlocked")
	}
	if !e.MeshTemporaryRoaming(s.apEntry.MAC) {
		t.Fatal("old expiry removed replacement timer")
	}
	select {
	case p = <-sent:
		t.Fatal("expired callback queued OFF behind replacement ON", p)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestMeshGlobalAutoSwitchEditCancelsTemporaryRestore(t *testing.T) {
	e, s, sent := requestTestSession(t)
	s.apEntry.MAC = "02:00:00:00:00:01"
	s.apEntry.MeshDevice = true
	s.apEntry.GeneralCapabilities = []uint32{1 << 11, 1 << 12}
	e.rememberMeshAP(s.statusLocked(), false)
	e.MeshAutoSwitch = func() bool { return false }
	e.startMeshTemporaryRoaming(s.apEntry.MAC)
	ackQueued(t, e, s, <-sent)
	e.meshMu.Lock()
	old := e.meshRoamGeneration[s.apEntry.MAC]
	e.meshMu.Unlock()
	e.CancelMeshTemporaryRoaming()
	if e.MeshTemporaryRoaming(s.apEntry.MAC) {
		t.Fatal("global switch left the temporary window open")
	}
	e.finishMeshTemporaryRoaming(s.apEntry.MAC, old)
	select {
	case packet := <-sent:
		t.Fatal("canceled timer restored an obsolete policy", packet)
	case <-time.After(20 * time.Millisecond):
	}
	e.startMeshTemporaryRoaming(s.apEntry.MAC)
	ackQueued(t, e, s, <-sent)
	e.finishMeshTemporaryRoaming(s.apEntry.MAC, old)
	if !e.MeshTemporaryRoaming(s.apEntry.MAC) {
		t.Fatal("old expiry removed a replacement after policy change")
	}
}

func TestMeshTemporaryRoamingCannotRearmAfterEngineClose(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.MeshDevice = true
	e.MeshAutoSwitch = func() bool { return false }
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e.startMeshTemporaryRoaming(s.apEntry.MAC)
	if e.MeshTemporaryRoaming(s.apEntry.MAC) {
		t.Fatal("late callback armed an engine-lifetime timer after shutdown")
	}
}
