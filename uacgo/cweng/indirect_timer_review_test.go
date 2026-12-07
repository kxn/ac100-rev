package cweng

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"sync"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestIndirectTimerTDCPSequenceUsesSignedFirmwareRange(t *testing.T) {
	var e Engine
	for _, tc := range []struct{ previous, want uint32 }{
		{0, 1}, {1, 2}, {0x7ffffffe, 0x7fffffff}, {0x7fffffff, 1},
		{0x80000000, 1}, {0xfffffffe, 1}, {0xffffffff, 1},
	} {
		e.tdcpSeq.Store(tc.previous)
		if got := e.nextTDCPSequence(); got != tc.want {
			t.Fatalf("previous=%08x got=%08x want=%08x", tc.previous, got, tc.want)
		}
	}
}

func TestIndirectTimerConcurrentTDCPSequenceWrapDoesNotDuplicate(t *testing.T) {
	var e Engine
	e.tdcpSeq.Store(0x7fffff00)
	const workers, perWorker = 16, 256
	ids := make(chan uint32, workers*perWorker)
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				ids <- e.nextTDCPSequence()
			}
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[uint32]bool{}
	for id := range ids {
		if id == 0 || id > 0x7fffffff || seen[id] {
			t.Fatal("shared RPC/notification/clock sequence out of range or duplicated", id)
		}
		seen[id] = true
	}
}

func TestIndirectTimerTimeSyncAndNotifyShareWrappedID(t *testing.T) {
	e, s, packets := requestTestSession(t)
	e.tdcpSeq.Store(0x7fffffff)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	readAndACK := func(want uint32) {
		t.Helper()
		select {
		case p := <-packets:
			b, ok := firstPrivateElement(p, 0x83)
			if !ok || len(b) < 9 || binary.BigEndian.Uint32(b) != want || b[8] != 0 {
				t.Fatal("wrong shared TDCP transaction on actual queued packet", want, b)
			}
			ack, _ := capwap.NewParsedPacket(8)
			ack.Control.SeqNum = p.Control.SeqNum
			setStationResult(ack, 0)
			e.handleSessionPacket(s, ack, ack.Assemble())
		case <-ctx.Done():
			t.Fatal("TDCP packet was not transmitted")
		}
	}
	ticket, err := e.QueueTimeSync(ctx, s.statusLocked())
	if err != nil || ticket == nil {
		t.Fatal("clock callback did not queue TDCP", err)
	}
	readAndACK(1)
	if _, err := ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.NotifyJSON(ctx, sessionID(s), json.RawMessage(`{"method":"get"}`)) }()
	readAndACK(2)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
