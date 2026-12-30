package gbalarm

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const (
	retentionInterval  = time.Hour
	retentionBatchSize = 500
)

// PurgeBefore 删除 created_at 严格早于 cutoff 的报警记录。
// 每批是一个独立的有限数据库操作，批量之间允许新告警继续入库；ctx 取消会在批次之间中断清理。
func (c Core) PurgeBefore(ctx context.Context, cutoff time.Time) (int64, error) {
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

// PurgeExpired 按默认保留策略（保留最近 100 天）清理，保留给默认策略调用与测试使用。
func (c Core) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	cutoff, ok := DefaultNotifyPolicy().RetentionCutoff(now)
	if !ok {
		return 0, nil
	}
	return c.PurgeBefore(ctx, cutoff)
}

// StartRetention 启动每小时清理任务；cutoff 回调根据当前清理策略（关闭/按天数/按日期）
// 返回本轮截止时间与是否执行。返回的函数用于取消任务并等待正在进行的数据库清理结束，可重复调用。
func (c Core) StartRetention(cutoff func(now time.Time) (time.Time, bool)) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(retentionInterval)
		defer ticker.Stop()
		c.runRetention(ctx, ticker.C, cutoff)
	}()
	return func() { cancel(); <-done }
}

func (c Core) runRetention(ctx context.Context, ticks <-chan time.Time, cutoff func(now time.Time) (time.Time, bool)) {
	for {
		select {
		case <-ctx.Done():
			return
		case now, ok := <-ticks:
			if !ok || ctx.Err() != nil {
				return
			}
			if cutoff == nil {
				return
			}
			at, enabled := cutoff(now)
			if !enabled {
				continue
			}
			n, err := c.PurgeBefore(ctx, at)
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
