package gbalarm

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type retentionStore struct {
	GBAlarmStorer
	calls   atomic.Int32
	cutoffs chan time.Time
}

func (s *retentionStore) DeleteBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	s.cutoffs <- cutoff
	if limit != retentionBatchSize {
		return 0, errors.New("invalid limit")
	}
	if s.calls.Add(1) == 1 {
		return 0, errors.New("temporary database failure")
	}
	return 0, nil
}

type retentionAggregate struct {
	Storer
	store GBAlarmStorer
}

func (s retentionAggregate) GBAlarm() GBAlarmStorer { return s.store }

func TestRetentionTickerRetriesAndStops(t *testing.T) {
	if retentionInterval != time.Hour || retentionPeriod != 100*24*time.Hour {
		t.Fatal("wrong retention schedule")
	}
	store := &retentionStore{cutoffs: make(chan time.Time, 2)}
	core := NewCore(retentionAggregate{store: store})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan time.Time, 2)
	done := make(chan struct{})
	go func() { defer close(done); core.runRetention(ctx, ticks) }()
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		ticks <- at
		select {
		case cutoff := <-store.cutoffs:
			if !cutoff.Equal(at.Add(-100 * 24 * time.Hour)) {
				t.Fatal(cutoff)
			}
		case <-time.After(time.Second):
			t.Fatal("worker did not process tick")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
	ticks <- now.Add(2 * time.Hour)
	if store.calls.Load() != 2 {
		t.Fatal("wrong attempts")
	}
	// Real lifecycle cleanup is idempotent and does not require a tick.
	stop := core.StartRetention()
	stop()
	stop()
}

type cancelRetentionStore struct {
	GBAlarmStorer
	started chan struct{}
}

func (s cancelRetentionStore) DeleteBefore(ctx context.Context, _ time.Time, _ int) (int64, error) {
	close(s.started)
	<-ctx.Done()
	return 0, ctx.Err()
}
func TestRetentionCancelsActiveDatabaseWork(t *testing.T) {
	store := cancelRetentionStore{started: make(chan struct{})}
	core := NewCore(retentionAggregate{store: store})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan time.Time, 1)
	ticks <- time.Now()
	done := make(chan struct{})
	go func() { defer close(done); core.runRetention(ctx, ticks) }()
	select {
	case <-store.started:
	case <-time.After(time.Second):
		t.Fatal("cleanup never started")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanup not canceled")
	}
}
