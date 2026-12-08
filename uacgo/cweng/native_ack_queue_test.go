package cweng

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
	"uacgo/capwap"
)

type nativeACKFixture struct {
	Rows []struct {
		Code            uint32  `json:"result_code"`
		ListenerFailure bool    `json:"listener_failure"`
		Fault           string  `json:"fault"`
		Type            uint32  `json:"message_type"`
		ProduceOne      bool    `json:"produce_one"`
		Trace           [][]any `json:"trace"`
	}
	Elements []struct {
		Type     uint32   `json:"message_type"`
		WBID     uint8    `json:"wbid"`
		Elements []uint16 `json:"elements"`
		Accepted bool     `json:"accepted"`
	} `json:"response_element_rows"`
}

func readNativeACKFixture(t *testing.T) nativeACKFixture {
	t.Helper()
	raw, err := os.ReadFile("../../docs/native-ack-queue-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var f nativeACKFixture
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Rows) != 40 || len(f.Elements) != 85 {
		t.Fatal("incomplete original ACK executions")
	}
	return f
}

// Input traces execute the original response dispatcher and real intrusive list
// operations. Missing-manager rows describe an allocation fault that this Go
// registry does not model; they are not claimed as a Go-equivalence case.
func TestNativeACKDependentPacketsAndContinuationPosition(t *testing.T) {
	for i, row := range readNativeACKFixture(t).Rows {
		if row.Fault == "manager" {
			continue
		}
		t.Run(fmt.Sprintf("row%d", i), func(t *testing.T) {
			e, s, sent := requestTestSession(t)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			s.mu.Lock()
			ap := s.statusLocked()
			s.mu.Unlock()
			listeners, completions, builds := 0, 0, 0
			e.reg.Register(row.Type, 100, "native-ACK-test", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool {
				listeners++
				return !row.ListenerFailure
			})
			request := func(tag byte) CommandRequest {
				return CommandRequest{Type: 7, Elements: []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, tag}}}, OnComplete: func(_ CommandResult, err error) {
					completions++
					if (row.Code != 0) != IsCommandRejection(err) {
						t.Errorf("packet result %v", err)
					}
				}}
			}
			stream, err := e.QueueBuildAP(ctx, ap, func() ([]CommandRequest, bool, error) {
				builds++
				if builds == 1 {
					return []CommandRequest{request(1), request(2)}, true, nil
				}
				if builds == 2 && row.ProduceOne {
					return []CommandRequest{request(4)}, true, nil
				}
				return nil, false, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			read := func() *capwap.ParsedPacket {
				select {
				case p := <-sent:
					return p
				case <-ctx.Done():
					t.Fatal("native queue stalled")
					return nil
				}
			}
			ack := func(p *capwap.ParsedPacket, wrong bool) {
				r, _ := capwap.NewParsedPacket(row.Type)
				r.Control.SeqNum = p.Control.SeqNum
				if wrong {
					r.Control.SeqNum++
				}
				value := make([]byte, 4)
				binary.BigEndian.PutUint32(value, row.Code)
				r.Elements = []capwap.Element{{Type: 0x21, Value: value}}
				e.handleSessionPacket(s, r, r.Assemble())
			}
			first := read()
			later, err := e.QueueAP(ctx, ap, 7, []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, 3}}})
			if err != nil {
				t.Fatal(err)
			}
			if row.Fault == "sequence" {
				ack(first, true)
				if listeners != 0 {
					t.Fatal("unmatched response dispatched listener")
				}
				select {
				case <-sent:
					t.Fatal("unmatched response advanced queue")
				default:
				}
			}
			want := []byte{1, 2, 3}
			if row.ProduceOne {
				want = []byte{1, 2, 4, 3}
			}
			var got []byte
			for j := range want {
				p := first
				if j > 0 {
					p = read()
				}
				got = append(got, p.Elements[0].Value[3])
				ack(p, false)
			}
			if _, err = stream.Wait(ctx); (row.Code != 0) != IsCommandRejection(err) {
				t.Fatal("stream rejection result", err)
			}
			if _, err = later.Wait(ctx); (row.Code != 0) != IsCommandRejection(err) {
				t.Fatal("later command result", err)
			}
			if !reflect.DeepEqual(got, want) || listeners != len(want) || completions != len(want)-1 {
				t.Fatal("queue/listener progress", got, want, listeners, completions)
			}
			if row.Fault == "none" {
				native := []byte{1}
				for _, ev := range row.Trace {
					if ev[0] == "send" {
						native = append(native, byte(ev[2].(float64)))
					}
				}
				if !reflect.DeepEqual(got, native) {
					t.Fatal("original send order differs", got, native)
				}
			}
		})
	}
}

func TestNativeResponseRequiredElements(t *testing.T) {
	for i, row := range readNativeACKFixture(t).Elements {
		p, _ := capwap.NewParsedPacket(row.Type)
		p.Header.Wbid = row.WBID
		for _, typ := range row.Elements {
			p.Elements = append(p.Elements, capwap.Element{Type: typ})
		}
		if got := nativeResponseElementsPresent(p); got != row.Accepted {
			t.Fatalf("native presence row %d got %v original %v", i, got, row.Accepted)
		}
	}
}

func TestCommandRejectionDoesNotHideTransportFailures(t *testing.T) {
	rejection := &CommandRejectedError{Code: 1}
	for _, err := range []error{rejection, fmt.Errorf("wrapped: %w", rejection), errors.Join(rejection, &CommandRejectedError{Code: 2})} {
		if !IsCommandRejection(err) {
			t.Fatal("lost negative response", err)
		}
	}
	for _, err := range []error{nil, errors.New("transport closed"), errors.Join(rejection, errors.New("transport closed"))} {
		if IsCommandRejection(err) {
			t.Fatal("softened transport failure", err)
		}
	}
}

func TestNativeACKTransportFailureRemovesReservedContinuation(t *testing.T) {
	e, s, sent := requestTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.mu.Lock()
	ap := s.statusLocked()
	s.mu.Unlock()
	calls := 0
	ticket, err := e.QueueBuildAP(ctx, ap, func() ([]CommandRequest, bool, error) {
		calls++
		return []CommandRequest{{Type: 7, OnComplete: func(_ CommandResult, err error) {
			if IsCommandRejection(err) {
				s.mu.Lock()
				s.teardown()
				s.mu.Unlock()
			}
		}}, {Type: 7}}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := <-sent
	r, _ := capwap.NewParsedPacket(8)
	r.Control.SeqNum = p.Control.SeqNum
	r.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 1}}}
	s.mu.Lock()
	s.acknowledge(r)
	s.mu.Unlock()
	if _, err = ticket.Wait(ctx); err == nil || IsCommandRejection(err) {
		t.Fatal("transport failure softened", err)
	}
	if calls != 1 {
		t.Fatal("reserved callback ran after transport failed", calls)
	}
	select {
	case <-sent:
		t.Fatal("closed transport sent dependency")
	default:
	}
}

func TestNativeACKInitialContinuationFollowsPreexistingControl(t *testing.T) {
	e, s, sent := requestTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.mu.Lock()
	ap := s.statusLocked()
	s.mu.Unlock()
	var control *CommandTicket
	calls := 0
	ticket, err := e.QueueBuildAP(ctx, ap, func() ([]CommandRequest, bool, error) {
		calls++
		if calls == 1 {
			var err error
			control, err = e.QueueAP(ctx, ap, 7, []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, 2}}})
			return []CommandRequest{{Type: 7, Elements: []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, 1}}}}}, true, err
		}
		if calls == 2 {
			return []CommandRequest{{Type: 7, Elements: []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, 3}}}}}, true, nil
		}
		return nil, false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []byte{1, 2, 3} {
		var p *capwap.ParsedPacket
		select {
		case p = <-sent:
		case <-ctx.Done():
			t.Fatal("continuation stalled")
		}
		if p.Elements[0].Value[3] != tag {
			t.Fatal("existing control displaced", p.Elements)
		}
		r, _ := capwap.NewParsedPacket(8)
		r.Control.SeqNum = p.Control.SeqNum
		r.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
		s.mu.Lock()
		s.acknowledge(r)
		s.mu.Unlock()
	}
	if _, err = ticket.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = control.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNativeACKProducerYieldRepostsAfterQueuedControl(t *testing.T) {
	raw, err := os.ReadFile("../../docs/native-ack-queue-evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rows []struct {
			Type  uint32 `json:"message_type"`
			Code  uint32 `json:"result_code"`
			Trace [][]any
		} `json:"yield_rows"`
	}
	if err = json.Unmarshal(raw, &fixture); err != nil || len(fixture.Rows) != 4 {
		t.Fatal("missing original yield executions", err)
	}
	for i, row := range fixture.Rows {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e, s, sent := requestTestSession(t)
			e.reg.Register(row.Type, 100, "failed-listener", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool { return false })
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			s.mu.Lock()
			ap := s.statusLocked()
			s.mu.Unlock()
			request := func(tag byte) CommandRequest {
				return CommandRequest{Type: 7, Elements: []capwap.Element{{Type: 0x17, Value: []byte{0, 0, 0, tag}}}}
			}
			builds := 0
			stream, err := e.QueueBuildAP(ctx, ap, func() ([]CommandRequest, bool, error) {
				builds++
				switch builds {
				case 1:
					return []CommandRequest{request(1), request(2)}, true, nil
				case 2:
					return nil, true, nil // native return3 reposts to the manager queue
				case 3:
					return []CommandRequest{request(4)}, true, nil
				default:
					return nil, false, nil
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			read := func() *capwap.ParsedPacket {
				select {
				case p := <-sent:
					return p
				case <-ctx.Done():
					t.Fatal("yield stalled queue")
					return nil
				}
			}
			first := read()
			control, err := e.QueueAP(ctx, ap, 7, request(3).Elements)
			if err != nil {
				t.Fatal(err)
			}
			got := []byte{}
			for n := 0; n < 4; n++ {
				p := first
				if n > 0 {
					p = read()
				}
				got = append(got, p.Elements[0].Value[3])
				ack, _ := capwap.NewParsedPacket(row.Type)
				ack.Control.SeqNum = p.Control.SeqNum
				ack.Elements = []capwap.Element{{Type: 0x21, Value: capwap.AppendUint32BE(nil, row.Code)}}
				e.handleSessionPacket(s, ack, ack.Assemble())
			}
			if _, err = stream.Wait(ctx); (row.Code != 0) != IsCommandRejection(err) {
				t.Fatal(err)
			}
			if _, err = control.Wait(ctx); (row.Code != 0) != IsCommandRejection(err) {
				t.Fatal(err)
			}
			native := []byte{1}
			for _, ev := range row.Trace {
				if ev[0] == "send" {
					native = append(native, byte(ev[2].(float64)))
				}
			}
			if !reflect.DeepEqual(got, native) || builds != 4 {
				t.Fatal("return3 differs from original", got, native, builds)
			}
		})
	}
}
