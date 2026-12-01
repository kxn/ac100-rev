package cweng

import (
	"testing"

	"uacgo/capwap"
)

func TestRegistryRunsLaterHandlersAfterFailure(t *testing.T) {
	r := newRegistry()
	called := false
	r.Register(9, 1, "first", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool {
		return false
	})
	r.Register(9, 2, "second", func(*Ctx, *capwap.ParsedPacket, *capwap.ParsedPacket) bool {
		called = true
		return true
	})
	if !r.handleMsg(&Ctx{}, 9, &capwap.ParsedPacket{}, &capwap.ParsedPacket{}) {
		t.Fatal("dispatch result = false, want true")
	}
	if !called {
		t.Fatal("later handler was not called after an earlier failure")
	}
}
