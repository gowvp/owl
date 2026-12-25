package gbsim

import (
	"context"
	"testing"
	"time"
)

func TestLivePacer(t *testing.T) {
	clock := time.Unix(1000, 0)
	var delays []time.Duration
	p := newLivePacer()
	p.now = func() time.Time { return clock }
	p.sleep = func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		clock = clock.Add(d)
		return nil
	}
	ctx := context.Background()
	if err := p.wait(ctx, 0); err != nil || len(delays) != 0 {
		t.Fatalf("first frame should send immediately: %v %v", err, delays)
	}
	if err := p.wait(ctx, 9000); err != nil || len(delays) != 1 || delays[0] != 100*time.Millisecond {
		t.Fatalf("second frame should wait 100ms: %v %v", err, delays)
	}
	if err := p.wait(ctx, 18000); err != nil || len(delays) != 2 || delays[1] != 100*time.Millisecond {
		t.Fatalf("third frame should wait 100ms: %v %v", err, delays)
	}
	// 落后超过阈值时重置基准，后续帧重新按实时节奏排布。
	clock = clock.Add(5 * time.Second)
	if err := p.wait(ctx, 27000); err != nil || len(delays) != 2 {
		t.Fatalf("late frame should send immediately: %v %v", err, delays)
	}
	if err := p.wait(ctx, 36000); err != nil || len(delays) != 3 || delays[2] != 100*time.Millisecond {
		t.Fatalf("frame after resync should wait 100ms: %v %v", err, delays)
	}
	// 时间戳回退按重置处理，不应阻塞或溢出。
	before := len(delays)
	if err := p.wait(ctx, 1000); err != nil || len(delays) != before {
		t.Fatalf("backward timestamp should resync immediately: %v %v", err, delays)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.wait(canceled, 9000); err == nil {
		t.Fatal("canceled context should fail")
	}
}
