package sms

import "testing"

func TestIsOnlineOnlyForCurrentEngine(t *testing.T) {
	n := NewNodeManager(nil)
	n.current.Store(&MediaServer{ID: DefaultMediaServerID, Status: true})
	if !n.IsOnline(DefaultMediaServerID) || n.IsOnline("secondary") {
		t.Fatal("only the current engine can be online")
	}
	n.current.Store(nil)
	if n.IsOnline(DefaultMediaServerID) {
		t.Fatal("detached engine still reported online")
	}
}
