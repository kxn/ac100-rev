package cweng

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
	"uacgo/capwap"
)

func TestFourRoundThreeFailedRetransmitKeepsTransaction(t *testing.T) {
	for _, recover := range []bool{false, true} {
		t.Run(map[bool]string{false: "exhaustion", true: "recovery"}[recover], func(t *testing.T) {
			e, s, _ := requestTestSession(t)
			s.apEntry.GeneralCapabilities[0] |= 1 << 11
			s.RetransInterval, s.RetransMax, s.RetransMode = 10, 2, 1
			attempts := make(chan *capwap.ParsedPacket, 4)
			n := 0
			e.sendToForTest = func(_ *net.UDPAddr, b []byte) error {
				n++
				p, err := capwap.ParsePacket(b)
				if err != nil {
					return err
				}
				attempts <- p
				if n == 2 || !recover && n > 1 {
					return errors.New("synthetic transient write failure")
				}
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			cmd, err := e.QueueAP(ctx, s.statusLocked(), 7, nil)
			if err != nil {
				t.Fatal(err)
			}
			var first uint8
			for i := 0; i < 3; i++ {
				select {
				case p := <-attempts:
					if i == 0 {
						first = p.Control.SeqNum
					} else if p.Control.SeqNum != first {
						t.Fatal("retry changed sequence")
					}
				case <-ctx.Done():
					t.Fatal("failed retry abandoned the transaction", i)
				}
			}
			if recover {
				ack, _ := capwap.NewParsedPacket(8)
				ack.Control.SeqNum = first
				setStationResult(ack, 0)
				e.handleSessionPacket(s, ack, ack.Assemble())
			}
			_, err = cmd.Wait(ctx)
			s.mu.Lock()
			dead := s.dead
			s.mu.Unlock()
			if recover && (err != nil || dead) || !recover && (err == nil || !dead || e.acData.RetransTimeout.Load() != 1) {
				t.Fatal("wrong ACK/exhaustion lifecycle", recover, err, dead)
			}
		})
	}
}
