package admin

import (
	"context"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
	"uacgo/cweng"
)

// An RD disable clears unconstructed rows immediately, even while another
// radio's immutable WLAN group waits for ACK. Its return3 repost lets the
// accepted RF control ahead of the producer that was previously ahead of it.
func TestWLANRadioCallbackDisableAndEnableDuringPendingACK(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx, _, _ = m.masterPolicyContext(ctx, ap)
	ctx = m.prepareWLANBatch(ctx, ap, cfg)
	entered, release := holdInterleaveACK(t, f)
	applied := make(chan error, 1)
	go func() { applied <- m.apply(ctx, ap, cfg.Services[0], cfg) }()
	var first *capwap.ParsedPacket
	select {
	case first = <-entered:
	case <-ctx.Done():
		t.Fatal("WLAN did not start")
	}
	off := false
	control, err := m.queueMasterCommand(ctx, ap, 7, radioElements(RadioSetting{Radio: 2, Enabled: &off}))
	if err != nil {
		t.Fatal(err)
	}
	m.radioWLANCallback(ctx, ap, 2, false)
	m.mu.Lock()
	state := m.wlanPackets[ap.ID]
	yielded := state.LastSend && state.Waiting
	cancelled := true
	for key, slot := range state.Slots {
		if key[0] == 2 {
			cancelled = cancelled && slot.Kind == 0x20 && !slot.Intent
		}
	}
	m.mu.Unlock()
	if !yielded || !cancelled {
		t.Fatal("RD callback waited for ACK or retained unsent ADDs", yielded, cancelled)
	}
	f.mu.Lock()
	f.dropACK = false
	f.mu.Unlock()
	release(first)
	if _, err = control.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-applied:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("disabled stream stalled")
	}
	if got := wlanStreamOperations(f); !reflect.DeepEqual(got, [][2]string{{"0400", "0102"}}) {
		t.Fatal("RD disable leaked unconstructed WLANs", got)
	}
	// Keep the ON ACK pending while the native callback republishes bindings.
	entered, release = holdInterleaveACK(t, f)
	on := true
	control, err = m.queueMasterCommand(ctx, ap, 7, radioElements(RadioSetting{Radio: 2, Enabled: &on}))
	if err != nil {
		t.Fatal(err)
	}
	m.radioWLANCallback(ctx, ap, 2, true)
	m.mu.Lock()
	flight := m.wlanPackets[ap.ID].Stream
	m.mu.Unlock()
	if flight == nil {
		t.Fatal("RD enable did not schedule bound ADDs before ACK")
	}
	var packet *capwap.ParsedPacket
	select {
	case packet = <-entered:
	case <-ctx.Done():
		t.Fatal("ON not sent")
	}
	// A negative ON response must not erase the already accepted DB callback.
	f.mu.Lock()
	f.dropACK = false
	f.onCommand = nil
	f.mu.Unlock()
	ack, _ := capwap.NewParsedPacket(8)
	ack.Control.SeqNum = packet.Control.SeqNum
	ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 1}}}
	_, _ = f.conn.Write(ack.Assemble())
	if _, err = control.Wait(ctx); !cweng.IsCommandRejection(err) {
		t.Fatal("negative ON result lost", err)
	}
	select {
	case <-flight.Done:
		if flight.Error != nil {
			t.Fatal(flight.Error)
		}
	case <-ctx.Done():
		t.Fatal("enabled stream stalled")
	}
	want := [][2]string{{"0400", "0102"}, {"0400", "0201"}, {"0400", "0203"}}
	if got := wlanStreamOperations(f); !reflect.DeepEqual(got, want) {
		t.Fatal("bound ADDs differ after RD enable", got, want)
	}
}

func TestWLANRadioCallbackLateEnableReadsCurrentRDState(t *testing.T) {
	m, f, ap, cfg := wlanStreamFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ctx, _, _ = m.masterPolicyContext(ctx, ap)
	// The logical bindings survive OFF; a previously accepted ON callback
	// cannot make ADD reachable after the current RD DB has become disabled.
	off := false
	cfg.Radios = []RadioSetting{{AP: ap.ID, Radio: 2, Enabled: &off}}
	m.mu.Lock()
	m.config = cfg
	m.assignments[ap.ID] = map[string]map[uint8]uint8{"first": {2: 3}, "middle": {2: 1}}
	m.mu.Unlock()
	m.radioWLANCallback(ctx, ap, 2, true)
	m.mu.Lock()
	flight := m.wlanPackets[ap.ID].Stream
	m.mu.Unlock()
	if flight != nil {
		select {
		case <-flight.Done:
			if flight.Error != nil {
				t.Fatal(flight.Error)
			}
		case <-ctx.Done():
			t.Fatal("late callback stalled")
		}
	}
	barrier, err := m.engine.QueueAP(ctx, ap, 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = barrier.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if got := wlanStreamOperations(f); len(got) != 0 {
		t.Fatal("late ON bypassed current RD status", got)
	}
}
