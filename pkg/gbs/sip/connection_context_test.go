package sip

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestRecordContextWriteCancellationDoesNotPoisonNextWrite(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	c := NewTCPConnection(a).(*connection)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	// Peer not reading: actual network conn blocks until per-write deadline.
	start := time.Now()
	if _, err := c.writeContext(ctx, []byte("blocked"), nil, true); err == nil {
		t.Fatal("blocked write succeeded")
	}
	if time.Since(start) > time.Second {
		t.Fatal("write failed to respect deadline")
	}
	done := make(chan string, 1)
	go func() { buf := make([]byte, 32); n, _ := b.Read(buf); done <- string(buf[:n]) }()
	ctx2, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if _, err := c.writeContext(ctx2, []byte("next"), nil, true); err != nil {
		t.Fatalf("prior deadline poisoned later write %v", err)
	}
	if got := <-done; got != "next" {
		t.Fatalf("unexpected %s", got)
	}
	// Cancel while another owner holds the write permit: no detached waiter.
	c.writePermit <- struct{}{}
	ctx3, stop3 := context.WithCancel(t.Context())
	stop3()
	_, err := c.writeContext(ctx3, []byte("waiter"), nil, true)
	<-c.writePermit
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled %v", err)
	}
}
