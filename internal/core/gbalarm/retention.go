package gbalarm

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const (
	retentionPeriod    = 100 * 24 * time.Hour
	retentionInterval  = time.Hour
	retentionBatchSize = 500
)

// PurgeExpired deletes alarms strictly older than 100 days since platform receipt.
// Each bounded database operation commits independently, allowing ingestion
// between batches, and cancellation interrupts the cleanup.
func (c Core) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	cutoff := now.Add(-retentionPeriod)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := c.store.GBAlarm().DeleteBefore(ctx, cutoff, retentionBatchSize)
		if err != nil {
			return total, fmt.Errorf("清理过期国标报警: %w", err)
		}
		total += n
		if n < retentionBatchSize {
			return total, nil
		}
	}
}

// StartRetention starts hourly cleanup and returns a shutdown function that
// cancels database work and waits for the worker to finish.
func (c Core) StartRetention() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(retentionInterval)
		defer ticker.Stop()
		c.runRetention(ctx, ticker.C)
	}()
	return func() { cancel(); <-done }
}

func (c Core) runRetention(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case now, ok := <-ticks:
			if !ok || ctx.Err() != nil {
				return
			}
			n, err := c.PurgeExpired(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					slog.WarnContext(ctx, "国标报警定时清理失败，下次继续", "err", err)
				}
			} else if n > 0 {
				slog.InfoContext(ctx, "国标报警历史清理完成", "deleted", n)
			}
		}
	}
}
