package gbsim

import (
	"context"
	"time"
)

const (
	// livePaceMaxLeadMS 是允许按时间戳平滑排队的最大超前量；更大幅度的
	// 时间戳跳变按新会话重新对齐，避免长时间阻塞。
	livePaceMaxLeadMS = 15_000
	// livePaceMaxLagMS 是允许落后的最大量；超过后重置基准，避免追赶突发。
	livePaceMaxLagMS = 2_000
	// rtpPaceRate/rtpPaceBurst 控制 UDP 发送突发，平滑大关键帧的包簇。
	rtpPaceRate  = 6 << 20
	rtpPaceBurst = 32 << 10
)

// livePacer 按 90kHz DTS 时间线把直播帧平滑到接近实时发送。
type livePacer struct {
	started  bool
	baseDTS  uint64
	baseTime time.Time
	lastDTS  uint64
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
}

func newLivePacer() *livePacer {
	return &livePacer{now: time.Now, sleep: sleepContext}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (p *livePacer) wait(ctx context.Context, dts uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := p.now()
	if !p.started {
		p.started, p.baseDTS, p.baseTime, p.lastDTS = true, dts, now, dts
		return nil
	}
	diff := (dts - p.lastDTS) & tsMask
	dueDelta := (dts - p.baseDTS) & tsMask
	maxLead := uint64(livePaceMaxLeadMS * 90)
	// 33 位时间戳回退或大幅跳变：重新对齐基准并立即继续。
	if diff > 1<<32 || diff > maxLead || dueDelta > maxLead {
		p.baseDTS, p.baseTime, p.lastDTS = dts, now, dts
		return nil
	}
	p.lastDTS = dts
	due := p.baseTime.Add(time.Duration(dueDelta) * time.Second / 90000)
	if !due.After(now) {
		if now.Sub(due) > livePaceMaxLagMS*time.Millisecond {
			p.baseDTS, p.baseTime = dts, now
		}
		return nil
	}
	return p.sleep(ctx, due.Sub(now))
}

// rtpPacer 用令牌桶限制 UDP 发送速率，避免大关键帧一次性打满对端接收缓冲。
type rtpPacer struct {
	rate, burst float64
	tokens      float64
	last        time.Time
}

func newRTPPacer(rate, burst float64) *rtpPacer {
	return &rtpPacer{rate: rate, burst: burst, tokens: burst, last: time.Now()}
}

func (p *rtpPacer) wait(ctx context.Context, size int) error {
	need := float64(size)
	if need > p.burst {
		need = p.burst
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := time.Now()
		if elapsed := now.Sub(p.last).Seconds(); elapsed > 0 {
			p.tokens = min(p.burst, p.tokens+elapsed*p.rate)
		}
		p.last = now
		if p.tokens >= need {
			p.tokens -= need
			return nil
		}
		wait := time.Duration((need - p.tokens) / p.rate * float64(time.Second))
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
