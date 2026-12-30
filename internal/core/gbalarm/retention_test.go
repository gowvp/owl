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

// batchRetentionStore 每次删除都返回满批（500），用于验证批次间的策略复核。
type batchRetentionStore struct {
	GBAlarmStorer
	calls atomic.Int32
}

func (s *batchRetentionStore) DeleteBefore(ctx context.Context, _ time.Time, limit int) (int64, error) {
	s.calls.Add(1)
	return int64(limit), nil
}

// 每批删除前重新读取策略：中途关闭策略后必须立即停止后续批次
func TestRetentionStopsMidBatchWhenPolicyDisabled(t *testing.T) {
	store := &batchRetentionStore{}
	core := NewCore(retentionAggregate{store: store})
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	policy := DefaultNotifyPolicy()
	policy.RetentionMode = RetentionModeDays
	policy.RetentionDays = 30
	reads := 0
	cutoffFn := func(at time.Time) (time.Time, bool) {
		reads++
		if reads == 1 {
			return policy.RetentionCutoff(at)
		}
		// 第一批删除后管理员关闭清理
		off := DefaultNotifyPolicy()
		return off.RetentionCutoff(at)
	}
	total, err := core.purgeWithPolicy(t.Context(), now, cutoffFn)
	if err != nil {
		t.Fatal(err)
	}
	if store.calls.Load() != 1 || total != retentionBatchSize {
		t.Fatalf("关闭策略后不得继续下一批: calls=%d total=%d", store.calls.Load(), total)
	}
}

// 每批删除前重新读取策略：中途延长保留期限（截止时间变早）后停止本轮，避免按旧截止时间继续删
func TestRetentionStopsMidBatchWhenPolicyChanged(t *testing.T) {
	store := &batchRetentionStore{}
	core := NewCore(retentionAggregate{store: store})
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	cutoffs := []time.Time{now.Add(-30 * 24 * time.Hour), now.Add(-90 * 24 * time.Hour)}
	reads := 0
	cutoffFn := func(time.Time) (time.Time, bool) {
		reads++
		if reads <= len(cutoffs) {
			return cutoffs[reads-1], true
		}
		return cutoffs[len(cutoffs)-1], true
	}
	total, err := core.purgeWithPolicy(t.Context(), now, cutoffFn)
	if err != nil {
		t.Fatal(err)
	}
	if store.calls.Load() != 1 || total != retentionBatchSize {
		t.Fatalf("策略变更后应停止本轮: calls=%d total=%d", store.calls.Load(), total)
	}
}

// 策略未变化时继续按批删除直到不足一批
func TestRetentionContinuesBatchesWhenPolicyUnchanged(t *testing.T) {
	var calls atomic.Int32
	store := &batchRetentionStore{}
	// 第一批满批 500，第二批返回 0（模拟已删完）
	storeFn := &drainAfterOneBatchStore{inner: store, calls: &calls}
	core := NewCore(retentionAggregate{store: storeFn})
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	policy := DefaultNotifyPolicy()
	policy.RetentionMode = RetentionModeDays
	policy.RetentionDays = 30
	total, err := core.purgeWithPolicy(t.Context(), now, policy.RetentionCutoff)
	if err != nil {
		t.Fatal(err)
	}
	if total != retentionBatchSize || store.calls.Load() != 1 || calls.Load() != 2 {
		t.Fatalf("策略不变应继续批次: total=%d full=%d calls=%d", total, store.calls.Load(), calls.Load())
	}
}

type drainAfterOneBatchStore struct {
	GBAlarmStorer
	inner *batchRetentionStore
	calls *atomic.Int32
}

func (s *drainAfterOneBatchStore) DeleteBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	s.calls.Add(1)
	if s.calls.Load() == 1 {
		return s.inner.DeleteBefore(ctx, cutoff, limit)
	}
	return 0, nil
}
