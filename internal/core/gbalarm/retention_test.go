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

func defaultRetentionCutoff(now time.Time) (time.Time, bool) {
	p := DefaultNotifyPolicy()
	p.RetentionMode = RetentionModeDays
	p.RetentionDays = DefaultRetentionDays
	return p.RetentionCutoff(now)
}

func TestRetentionTickerRetriesAndStops(t *testing.T) {
	if retentionInterval != time.Hour {
		t.Fatal("wrong retention interval")
	}
	store := &retentionStore{cutoffs: make(chan time.Time, 2)}
	core := NewCore(retentionAggregate{store: store})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan time.Time, 2)
	done := make(chan struct{})
	go func() { defer close(done); core.runRetention(ctx, ticks, defaultRetentionCutoff) }()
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
	stop := core.StartRetention(defaultRetentionCutoff)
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
	go func() { defer close(done); core.runRetention(ctx, ticks, defaultRetentionCutoff) }()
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

// 策略关闭时跳过清理，不调用数据库删除
func TestRetentionSkipsWhenDisabled(t *testing.T) {
	store := &retentionStore{cutoffs: make(chan time.Time, 1)}
	core := NewCore(retentionAggregate{store: store})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan time.Time, 1)
	done := make(chan struct{})
	policy := DefaultNotifyPolicy()
	policy.RetentionMode = RetentionModeOff
	go func() {
		defer close(done)
		core.runRetention(ctx, ticks, func(now time.Time) (time.Time, bool) { return policy.RetentionCutoff(now) })
	}()
	ticks <- time.Now()
	time.Sleep(20 * time.Millisecond)
	if store.calls.Load() != 0 {
		t.Fatal("关闭清理时不得调用数据库删除")
	}
	cancel()
	<-done
}
