package cweng

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestChecksumSnapshotDoesNotReplaceNewerDesiredDB(t *testing.T) {
	e, s, sent := requestTestSession(t)
	path := filepath.Join(t.TempDir(), "config-checksums.json")
	if err := e.UseConfigChecksumStore(path); err != nil {
		t.Fatal(err)
	}
	old, desired := [16]byte{1}, [16]byte{2}
	if err := e.SetDesiredConfigChecksum(sessionID(s), desired); err != nil {
		t.Fatal(err)
	}
	ticket, err := e.QueueChecksumSnapshot(context.Background(), s.statusLocked(), old)
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	if !bytes.Equal(p.Elements[0].Value[10:], old[:]) {
		t.Fatal("saved timer payload replaced by current DB sum")
	}
	ackQueued(t, e, s, p)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	// The generic packet queue is neutral too; it cannot implicitly learn
	// a controller DB value from an outgoing16-byte payload.
	ticket, err = e.QueueAP(ctx, s.statusLocked(), 7, []capwap.Element{vendorElement(0x41, old[:])})
	if err != nil {
		t.Fatal(err)
	}
	p = <-sent
	ackQueued(t, e, s, p)
	if _, err := ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	other := &Engine{}
	if err := other.UseConfigChecksumStore(path); err != nil || other.configChecksum(sessionID(s)) != desired {
		t.Fatal("timer delivery rolled back desired state", err)
	}
}

func TestChecksumDesiredEntryDeletionPersistsWithoutAffectingPeers(t *testing.T) {
	e := &Engine{}
	path := filepath.Join(t.TempDir(), "config-checksums.json")
	if err := e.UseConfigChecksumStore(path); err != nil {
		t.Fatal(err)
	}
	for key, sum := range map[string][16]byte{"removed": {1}, "kept": {2}} {
		if err := e.SetDesiredConfigChecksum(key, sum); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.ForgetDesiredConfigChecksum("removed"); err != nil {
		t.Fatal(err)
	}
	if err := e.ForgetDesiredConfigChecksum("removed"); err != nil {
		t.Fatal("entry deletion was not idempotent", err)
	}
	other := &Engine{}
	if err := other.UseConfigChecksumStore(path); err != nil || other.configChecksum("removed") != [16]byte{} || other.configChecksum("kept") != [16]byte{2} {
		t.Fatal("deleted checksum survived or peer checksum changed", err)
	}
}

func TestMasterAddressesPrecedeCallbacksAndUseCapability34(t *testing.T) {
	e, s, sent := requestTestSession(t)
	e.ControlIP = [4]byte{192, 0, 2, 254}
	e.ControlIPv6 = [16]byte{0x20, 1, 0xd, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	s.apEntry.GeneralCapabilities = []uint32{0, 1<<19 | 1<<2}
	e.RegisterObservationHandlers()
	e.OnAPState = func(ap APStatus) {
		// State publication can wake another producer immediately; its
		// work must also be behind addresses, before the master callback.
		if _, err := e.QueueAP(context.Background(), ap, 7, []capwap.Element{{Type: 0x28, Value: []byte{1}}}); err != nil {
			t.Error(err)
		}
	}
	e.OnMaster = func(ap APStatus) {
		// Callback-generated commands must be behind the address request.
		if _, err := e.QueueAP(context.Background(), ap, 7, []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, 1}}}); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	read := func() *capwap.ParsedPacket {
		t.Helper()
		select {
		case p := <-sent:
			return p
		case <-ctx.Done():
			t.Fatal("master command missing")
			return nil
		}
	}
	for i := 0; i < 2; i++ {
		req, _ := capwap.NewParsedPacket(9)
		req.Elements = []capwap.Element{vendorElement(0x41, make([]byte, 16))}
		rsp, _ := capwap.NewParsedPacket(10)
		s.mu.Lock()
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
		s.mu.Unlock()
		p := read()
		if p.Control.MsgType != 7 || len(p.Elements) != 2 || p.Elements[0].Type != 0x1e || !bytes.Equal(p.Elements[0].Value, e.ControlIP[:]) || p.Elements[1].Type != 0x36 || !bytes.Equal(p.Elements[1].Value, e.ControlIPv6[:]) {
			t.Fatal("master address elements or order differ", p)
		}
		select {
		case <-sent:
			t.Fatal("callback bypassed address ACK")
		default:
		}
		ackQueued(t, e, s, p)
		p = read()
		if i == 0 {
			if len(p.Elements) != 1 || p.Elements[0].Type != 0x28 {
				t.Fatal("state publication bypassed the address request", p)
			}
			ackQueued(t, e, s, p)
			p = read()
		}
		if len(p.Elements) != 1 || p.Elements[0].Type != 0x17 {
			t.Fatal("unexpected master callback command", p)
		}
		ackQueued(t, e, s, p)
	}
	s.apEntry.GeneralCapabilities[1] &^= 1 << 2
	s.mu.Lock()
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{vendorElement(0x41, make([]byte, 16))}
	rsp, _ := capwap.NewParsedPacket(10)
	e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	s.mu.Unlock()
	p := read()
	if len(p.Elements) != 1 || p.Elements[0].Type != 0x17 {
		t.Fatal("address sent without capability34", p)
	}
	ackQueued(t, e, s, p)
}

func TestControllerChecksumPersistsDesiredBeforeMarkerAcrossRestart(t *testing.T) {
	e, s, sent := requestTestSession(t)
	path := filepath.Join(t.TempDir(), "config-checksums.json")
	if err := e.UseConfigChecksumStore(path); err != nil {
		t.Fatal(err)
	}
	sum := [16]byte{1, 2, 3}
	if err := e.SetDesiredConfigChecksum(sessionID(s), sum); err != nil {
		t.Fatal(err)
	}
	ticket, err := e.QueueAP(context.Background(), s.statusLocked(), 7, []capwap.Element{vendorElement(0x41, sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	ackQueued(t, e, s, p)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err = ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	other := &Engine{}
	if err = other.UseConfigChecksumStore(path); err != nil {
		t.Fatal(err)
	}
	if other.configChecksum(sessionID(s)) != sum {
		t.Fatal("controller marker lost across restart")
	}
}
func TestMultiLinkCapability51PromotesOnChecksumButCapability4RequiresLink(t *testing.T) {
	for _, dual := range []bool{false, true} {
		e, s, _ := requestTestSession(t)
		e.RegisterObservationHandlers()
		s.apEntry.GeneralCapabilities = []uint32{0, 1 << 19}
		if dual {
			s.apEntry.GeneralCapabilities[0] |= 1 << 4
		}
		s.onAPState = e.observeSessionState
		s.multiLink, s.multiLinkSet = 0, false
		resyncs := 0
		e.OnConfigurationResync = func(APStatus) { resyncs++ }
		req, _ := capwap.NewParsedPacket(9)
		req.Elements = []capwap.Element{vendorElement(0x41, append([]byte{1}, make([]byte, 15)...))}
		rsp, _ := capwap.NewParsedPacket(10)
		s.mu.Lock()
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
		state := s.statusLocked()
		s.mu.Unlock()
		if dual {
			if len(rsp.Elements) != 0 || state.ConfigurationActive() || resyncs != 0 {
				t.Fatal("capability4 bypassed explicit master claim", rsp.Elements)
			}
		} else {
			if len(rsp.Elements) != 1 || rsp.Elements[0].Value[10] != 1 || !state.ConfigurationActive() || resyncs != 1 || e.ActiveAPCount() != 1 {
				t.Fatal("capability51 checksum failed to activate configuration", rsp.Elements, state, resyncs)
			}
		}
	}
}

func TestMasterCallbackRunsEvenWithMatchingChecksum(t *testing.T) {
	e, s, _ := requestTestSession(t)
	s.apEntry.GeneralCapabilities = []uint32{0, 1 << 19}
	e.RegisterObservationHandlers()
	master, resync := 0, 0
	e.OnMaster = func(APStatus) { master++ }
	e.OnConfigurationResync = func(APStatus) { resync++ }
	req, _ := capwap.NewParsedPacket(9)
	req.Elements = []capwap.Element{vendorElement(0x41, make([]byte, 16))}
	for i := 0; i < 2; i++ {
		rsp, _ := capwap.NewParsedPacket(10)
		e.reg.handleMsg(&Ctx{Session: s}, 9, req, rsp)
	}
	if master != 2 || resync != 0 {
		t.Fatal("matching checksum suppressed a master callback or forced configuration", master, resync)
	}
}
