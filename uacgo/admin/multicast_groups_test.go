package admin

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestMulticastListWireAndRemovalThroughUDP(t *testing.T) {
	rows := []MulticastGroup{{IP: "239.1.2.3", Enabled: true, Relay: true}, {IP: "ff02::1", Enabled: true}, {IP: "239.1.1.1"}}
	if err := validateMulticastGroups(rows); err != nil {
		t.Fatal(err)
	}
	want := []byte{0, 0, 0, 2, 1, 1, 239, 1, 2, 3, 0, 2, 255, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	if got := multicastGroupValue(rows); !bytes.Equal(got, want) {
		t.Fatalf("list %x", got)
	}
	if validateMulticastGroups([]MulticastGroup{{IP: "192.0.2.1"}}) == nil {
		t.Fatal("unicast accepted")
	}
	m, e := testController(t)
	f, ap := newDeferredAP(t, e)
	ap.GeneralCapabilities = []uint32{0, 1 << 11}
	m.mu.Lock()
	m.known[ap.ID] = ap
	m.mu.Unlock()
	if w := callManagement(t, m, "POST", "multicast-groups", rows); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.applyMulticastGroups(context.Background(), ap, m.snapshot())
	if w := callManagement(t, m, "POST", "multicast-groups", []MulticastGroup{}); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	m.applyMulticastGroups(context.Background(), ap, m.snapshot())
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.packets[len(f.packets)-1].Elements[0]
	if !bytes.Equal(last.Value[10:], []byte{0, 0, 0, 0}) {
		t.Fatal("empty group list was not sent to clear AP")
	}
}

func TestMulticastWhiteListLimitAndNoPrefixEncoding(t *testing.T) {
	rows := make([]MulticastGroup, 32)
	for i := range rows {
		rows[i] = MulticastGroup{IP: fmt.Sprintf("239.1.1.%d", i+1), Enabled: true, Relay: true}
	}
	if err := validateMulticastGroups(rows); err != nil {
		t.Fatal(err)
	}
	if b := multicastGroupValue(rows); len(b) != 4+32*6 || b[3] != 32 {
		t.Fatal("incorrect full IPv4 white list length/count")
	}
	if err := validateMulticastGroups(append(rows, MulticastGroup{IP: "239.1.2.1"})); err == nil {
		t.Fatal("33rd controller slot accepted")
	}
	for _, ip := range []string{"239.1.0.0/16", "ff00::/8"} {
		if err := validateMulticastGroups([]MulticastGroup{{IP: ip}}); err == nil || !strings.Contains(err.Error(), "网段") {
			t.Fatal("prefix not rejected explicitly", ip, err)
		}
	}
	// relay=0 is still an active multicast forwarding entry, not a deny.
	b := multicastGroupValue([]MulticastGroup{{IP: "239.1.1.1", Enabled: true, Relay: false}})
	if len(b) != 10 || b[3] != 1 || b[4] != 0 {
		t.Fatal("multicast-forward entry omitted or changed to a deny", b)
	}
}
