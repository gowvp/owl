package gbs

import (
	"testing"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

// TestPlayReusable 覆盖并发守卫的三态判定：进行中 / 刚应答（宽限期）/ 僵尸。
// 背景：2026-12-15 真机回归，钩子风暴让同一通道 6 秒内被 4 次 Play "先停止再播放"，
// 每次都把刚成功的 INVITE 协商 BYE 掉，设备最终主动放弃推流。
func TestPlayReusable(t *testing.T) {
	now := time.Now()
	resp := &sip.Response{}
	tests := []struct {
		name string
		s    *Streams
		want bool
	}{
		{"nil 条目", nil, false},
		{"从未发起（invitedAt 零值）", &Streams{}, false},
		{"INVITE 进行中 10s", &Streams{invitedAt: now.Add(-10 * time.Second)}, true},
		{"INVITE 进行中 24s（窗口内）", &Streams{invitedAt: now.Add(-24 * time.Second)}, true},
		{"INVITE 26s 无应答（僵尸）", &Streams{invitedAt: now.Add(-26 * time.Second)}, false},
		{"已应答 5s（媒体宽限期内）", &Streams{invitedAt: now.Add(-5 * time.Second), Resp: resp}, true},
		{"已应答 16s 未收到流（宽限期过）", &Streams{invitedAt: now.Add(-16 * time.Second), Resp: resp}, false},
		{"已应答 60s 但 ZLM 已确认收流（健康长流）", &Streams{invitedAt: now.Add(-60 * time.Second), Resp: resp, Stream: true}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := playReusable(tt.s, now); got != tt.want {
				t.Errorf("playReusable() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestMatchStopTarget 回归防护：T=nil 只能停"该通道"的全部类型流，
// 不能误伤同设备其他通道（旧实现按 DeviceID 前缀匹配整个设备）。
func TestMatchStopTarget(t *testing.T) {
	const prefix = "play:dev1:"
	t0, t1, t2 := 0, 1, 2
	tests := []struct {
		name string
		key  string
		t    *int
		want bool
	}{
		{"T=nil 命中本通道实时", prefix + "chX", nil, true},
		{"T=nil 命中本通道回放", prefix + "chX_playback", nil, true},
		{"T=nil 命中本通道下载", prefix + "chX_download", nil, true},
		{"T=nil 不误伤兄弟通道实时", prefix + "chY", nil, false},
		{"T=nil 不误伤兄弟通道回放", prefix + "chY_playback", nil, false},
		{"T=0 只命中实时", prefix + "chX", &t0, true},
		{"T=0 不命中回放", prefix + "chX_playback", &t0, false},
		{"T=1 只命中回放", prefix + "chX_playback", &t1, true},
		{"T=2 只命中下载", prefix + "chX_download", &t2, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchStopTarget(tt.key, prefix, "chX", tt.t); got != tt.want {
				t.Errorf("matchStopTarget(%q, T=%v) = %v, want %v", tt.key, tt.t, got, tt.want)
			}
		})
	}
}
