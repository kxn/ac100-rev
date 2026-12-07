package cweng

import (
	"testing"
	"time"
	"uacgo/capwap"
)

func queuedControlTestSession(t *testing.T) (*Engine, *Session, func() *capwap.ParsedPacket) {
	t.Helper()
	e, s, sent := requestTestSession(t)
	captured := make(chan *capwap.ParsedPacket, 8)
	quit := make(chan struct{})
	t.Cleanup(func() { close(quit) })
	go func() {
		for {
			select {
			case p := <-sent:
				ack, _ := capwap.NewParsedPacket(p.Control.MsgType + 1)
				ack.Control.SeqNum = p.Control.SeqNum
				ack.Elements = []capwap.Element{{Type: 0x21, Value: []byte{0, 0, 0, 0}}}
				e.handleSessionPacket(s, ack, ack.Assemble())
				select {
				case captured <- p:
				case <-quit:
					return
				}
			case <-quit:
				return
			}
		}
	}()
	read := func() *capwap.ParsedPacket {
		t.Helper()
		select {
		case p := <-captured:
			return p
		case <-time.After(time.Second):
			t.Fatal("queued control packet missing")
			return nil
		}
	}
	return e, s, read
}
