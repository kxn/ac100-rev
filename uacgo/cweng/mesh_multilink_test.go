package cweng

import (
	"testing"
	"time"
)

func TestEncapsulatedRouterInheritsCAPMasterAndStandbyCallbacks(t *testing.T) {
	e, parent, _ := requestTestSession(t)
	parent.apEntry.MAC = "02:00:00:00:00:01"
	parent.apEntry.MeshDevice = true
	parent.multiLinkSet = true
	e.observeSessionState(parent.statusLocked())
	child := meshTransportChildForTest(e, parent)
	child.apEntry.ProductType = 1
	child.onAPState = e.observeSessionState
	child.State = StateConfigure
	child.enterRun()
	child.State = StateRun
	if child.statusLocked().ConfigurationActive() {
		t.Fatal("child router became master under standby CAP")
	}
	states := make(chan APStatus, 4)
	resync := make(chan APStatus, 2)
	e.OnAPState = func(ap APStatus) {
		if ap.ID == child.apEntry.MAC {
			states <- ap
		}
	}
	e.OnConfigurationResync = func(ap APStatus) { resync <- ap }
	for _, link := range []uint32{1, 0} {
		parent.multiLink = link
		e.observeSessionState(parent.statusLocked())
		select {
		case ap := <-states:
			if ap.MultiLink != link || ap.ConfigurationActive() != (link == 1) {
				t.Fatal("wrong child link callback", ap.MultiLink, ap.ConfigurationActive())
			}
		case <-time.After(time.Second):
			t.Fatal("CAP switch did not reach child router")
		}
	}
	select {
	case ap := <-resync:
		if ap.ID != child.apEntry.MAC {
			t.Fatal("wrong resync target")
		}
	case <-time.After(time.Second):
		t.Fatal("child master entry did not resync")
	}
}
