package gbs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/ixugo/goddd/pkg/reason"
)

// fakeMemoryStorer 仅实现 QueryRecordInfo 离线分支所需的 MemoryStorer
type fakeMemoryStorer struct{}

func (fakeMemoryStorer) LoadOrStore(deviceID string, value *Device)           {}
func (fakeMemoryStorer) LoadDeviceToMemory(conn sip.Connection)               {}
func (fakeMemoryStorer) RangeDevices(fn func(key string, value *Device) bool) {}
func (fakeMemoryStorer) Change(deviceID string, changeFn func(*ipc.Device) error, changeFn2 func(*Device)) error {
	return nil
}
func (fakeMemoryStorer) Load(deviceID string) (*Device, bool)                   { return nil, false }
func (fakeMemoryStorer) Store(deviceID string, value *Device)                   {}
func (fakeMemoryStorer) DeleteDevice(deviceID string)                           {}
func (fakeMemoryStorer) GetChannel(deviceID, channelID string) (*Channel, bool) { return nil, false }

func TestQueryRecordInfoRangeInvalid(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()
	_, err := api.QueryRecordInfo(context.Background(), "ch1", "dev1", "dev1", now, now, "time", "q-1")
	if !errors.Is(err, ErrRecordRangeInvalid) {
		t.Fatalf("end<=start 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
	_, err = api.QueryRecordInfo(context.Background(), "ch1", "dev1", "dev1", now+3600, now, "time", "q-1")
	if !errors.Is(err, ErrRecordRangeInvalid) {
		t.Fatalf("end<start 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
}

func TestQueryRecordInfoDeviceOffline(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()
	_, err := api.QueryRecordInfo(context.Background(), "ch1", "dev1", "dev1", now-3600, now, "time", "q-1")
	if !errors.Is(err, ErrDeviceOffline) {
		t.Fatalf("设备不存在应返回 ErrDeviceOffline，实际: %v", err)
	}
}

func TestTransRecordList(t *testing.T) {
	day := func(y int, m time.Month, d, hh, mm, ss int) int64 {
		return time.Date(y, m, d, hh, mm, ss, 0, time.Local).Unix()
	}

	t.Run("空输入", func(t *testing.T) {
		res := transRecordList(nil)
		if res.DayTotal != 0 || res.TimeNum != 0 || len(res.Data) != 0 {
			t.Fatalf("空输入应返回零值 Records，实际 %+v", res)
		}
	})

	t.Run("单天单段", func(t *testing.T) {
		s, e := day(2026, 12, 1, 9, 0, 0), day(2026, 12, 1, 10, 0, 0)
		res := transRecordList([]recSeg{{start: s, end: e, typ: "time"}})
		if res.DayTotal != 1 || res.TimeNum != 1 || len(res.Data) != 1 {
			t.Fatalf("应为 1 天 1 段，实际 %+v", res)
		}
		if res.Data[0].Date != "2026-12-01" {
			t.Fatalf("日期应为 2026-12-01，实际 %s", res.Data[0].Date)
		}
		item := res.Data[0].Items[0]
		if item.Start != s || item.End != e {
			t.Fatalf("时段应为 [%d,%d]，实际 [%d,%d]", s, e, item.Start, item.End)
		}
	})

	t.Run("连续时段合并", func(t *testing.T) {
		s := day(2026, 12, 1, 9, 0, 0)
		res := transRecordList([]recSeg{
			{start: s, end: s + 3600, typ: "time"},
			{start: s + 3600, end: s + 7200, typ: "time"},
		})
		if res.TimeNum != 1 {
			t.Fatalf("连续两段应合并为 1 段，实际 %d 段", res.TimeNum)
		}
		item := res.Data[0].Items[0]
		if item.Start != s || item.End != s+7200 {
			t.Fatalf("合并后应为 [%d,%d]，实际 [%d,%d]", s, s+7200, item.Start, item.End)
		}
	})

	t.Run("同天不连续两段", func(t *testing.T) {
		s := day(2026, 12, 1, 9, 0, 0)
		res := transRecordList([]recSeg{
			{start: s, end: s + 3600, typ: "time"},
			{start: s + 7200, end: s + 10800, typ: "alarm"},
		})
		if res.DayTotal != 1 || res.TimeNum != 2 {
			t.Fatalf("应为 1 天 2 段，实际 %d 天 %d 段", res.DayTotal, res.TimeNum)
		}
	})

	t.Run("跨天拆分", func(t *testing.T) {
		s := day(2026, 12, 1, 23, 0, 0)
		e := day(2026, 12, 2, 1, 0, 0)
		res := transRecordList([]recSeg{{start: s, end: e, typ: "time"}})
		if res.DayTotal != 2 || res.TimeNum != 2 || len(res.Data) != 2 {
			t.Fatalf("跨天应拆为 2 天 2 段，实际 %d 天 %d 段", res.DayTotal, res.TimeNum)
		}
		if res.Data[0].Date != "2026-12-01" || res.Data[1].Date != "2026-12-02" {
			t.Fatalf("日期顺序应为 12-01、12-02，实际 %s、%s", res.Data[0].Date, res.Data[1].Date)
		}
		// 第一天段止于 次日 00:00（排他），第二天段始于 00:00
		if res.Data[0].Items[0].End != day(2026, 12, 2, 0, 0, 0) {
			t.Fatalf("第一天段应止于 次日 00:00（排他），实际 %d", res.Data[0].Items[0].End)
		}
		if res.Data[1].Items[0].Start != day(2026, 12, 2, 0, 0, 0) {
			t.Fatalf("第二天段应始于 00:00，实际 %d", res.Data[1].Items[0].Start)
		}
	})
}

func TestNormalizeRecordType(t *testing.T) {
	cases := map[string]string{
		"":       "time",
		"time":   "time",
		"event":  "alarm",
		"alarm":  "alarm",
		"manual": "manual",
		"all":    "all",
		"bogus":  "time",
	}
	for in, want := range cases {
		if got := normalizeRecordType(in); got != want {
			t.Errorf("normalizeRecordType(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestTransRecordListTypeMerge(t *testing.T) {
	day := func(y int, m time.Month, d, hh, mm, ss int) int64 {
		return time.Date(y, m, d, hh, mm, ss, 0, time.Local).Unix()
	}
	t.Run("相邻不同类型不合并", func(t *testing.T) {
		s := day(2026, 12, 1, 9, 0, 0)
		res := transRecordList([]recSeg{
			{start: s, end: s + 3600, typ: "time"},
			{start: s + 3600, end: s + 7200, typ: "alarm"},
		})
		if res.TimeNum != 2 {
			t.Fatalf("相接但类型不同的两段不应合并，实际 %d 段", res.TimeNum)
		}
		items := res.Data[0].Items
		if items[0].Type != "time" || items[1].Type != "alarm" {
			t.Fatalf("类型应透传为 time、alarm，实际 %q、%q", items[0].Type, items[1].Type)
		}
	})
	t.Run("同类型合并且跨天保留类型", func(t *testing.T) {
		s := day(2026, 12, 1, 22, 0, 0)
		res := transRecordList([]recSeg{
			{start: s, end: s + 3600, typ: "manual"},
			{start: s + 3600, end: s + 7200, typ: "manual"},
			{start: s + 7200, end: s + 10800, typ: "manual"},
		})
		if res.DayTotal != 2 || res.TimeNum != 2 {
			t.Fatalf("同类型相接三段应合并后跨天拆 2 段，实际 %d 天 %d 段", res.DayTotal, res.TimeNum)
		}
		for _, d := range res.Data {
			for _, it := range d.Items {
				if it.Type != "manual" {
					t.Fatalf("跨天拆分后每段都应保留类型 manual，实际 %q", it.Type)
				}
			}
		}
	})
}

// onlineMemoryStorer 返回一台在线设备的内存存储（用于走 QueryRecordInfo 的完整路径）
type onlineMemoryStorer struct {
	fakeMemoryStorer
	dev *Device
}

func (s onlineMemoryStorer) Load(deviceID string) (*Device, bool) {
	if s.dev != nil {
		return s.dev, true
	}
	return nil, false
}

// TestQueryRecordInfoBudgetPartial 回归（评审 #85 三次-1）：总预算到期时立即收口已收到的条目，
// 有记录就按 partial=true 返回，而不是让各环节（排队/发送/分片）各自再叠加等待。
func TestQueryRecordInfoBudgetPartial(t *testing.T) {
	prevSend := sendRecordInfoRequest
	t.Cleanup(func() { sendRecordInfoRequest = prevSend })

	const devID = "34020000001320000011"
	const ch, qid = "ch-budget", "q-budget"
	now := time.Now().Unix()
	// 模拟设备只回出 1/2 条（不 complete），随后总预算到期
	sendRecordInfoRequest = func(_ context.Context, srv *Server, d *Device, targetID string, sn int, start, end int64, recType string) error {
		go func() {
			time.Sleep(20 * time.Millisecond)
			it := RecordItem{
				StartTime: time.Unix(now-1800, 0).In(time.Local).Format("2006-01-02T15:04:05"),
				EndTime:   time.Unix(now-1200, 0).In(time.Local).Format("2006-01-02T15:04:05"),
				FilePath:  "/slow-1.mp4",
			}
			_recordQueries.deliver(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2, Item: []RecordItem{it}})
		}()
		return nil
	}
	api := &GB28181API{svr: &Server{memoryStorer: onlineMemoryStorer{dev: &Device{IsOnline: true}}}}
	// 上层传入的总预算 deadline（等价于 HTTP 层入口建立的 deadline）：到期应立即收口
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	recs, err := api.QueryRecordInfo(ctx, ch, devID, devID, now-3600, now, "time", qid)
	if err != nil {
		t.Fatalf("预算到期且有已收条目应返回 partial 结果而不是错误: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("预算到期应立即收口，不应额外等待，实际耗时 %s", elapsed)
	}
	if !recs.Partial || recs.Received != 1 || recs.SumNum != 2 || recs.QueryID != qid {
		t.Fatalf("应返回 partial 且 received=1/sum_num=2，实际 %+v", recs)
	}
	p, ok := GetOpProgress(ch, qid)
	if !ok || p.State != "done" || p.Items != 1 || p.SumNum != 2 {
		t.Fatalf("进度应已收口为 done/items=1/sum_num=2，实际 %+v ok=%v", p, ok)
	}
}

// TestQueryRecordInfoQueuedCancel 回归（评审 #85 三次-2）：B 排队等待期间取消，A 释放后 B 不得再发
// SIP 请求；随后 C 正常执行。取消的 B 进度终态为 failed 且带取消原因。
func TestQueryRecordInfoQueuedCancel(t *testing.T) {
	prevSend := sendRecordInfoRequest
	t.Cleanup(func() { sendRecordInfoRequest = prevSend })

	const devID = "34020000001320000012"
	now := time.Now().Unix()

	var mu sync.Mutex
	sends := 0
	sent := make(chan struct{}, 4)
	// A 的发送不回帧（一直等到取消/超时），C 的发送立即回 SumNum=0 空目录
	sendRecordInfoRequest = func(_ context.Context, srv *Server, d *Device, targetID string, sn int, start, end int64, recType string) error {
		mu.Lock()
		sends++
		n := sends
		mu.Unlock()
		sent <- struct{}{}
		if n == 2 { // C（第二次真正发出的请求）立即回空目录
			_recordQueries.deliver(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 0})
		}
		return nil
	}
	api := &GB28181API{svr: &Server{memoryStorer: onlineMemoryStorer{dev: &Device{IsOnline: true}}}}

	// A：占用设备队列（不回帧）
	aCtx, aCancel := context.WithCancel(context.Background())
	aDone := make(chan error, 1)
	go func() {
		_, err := api.QueryRecordInfo(aCtx, "ch-A", devID, devID, now-3600, now, "time", "q-A")
		aDone <- err
	}()
	<-sent // 等 A 已发出（占着队列）

	// B：同设备排队；取消其 ctx
	bCtx, bCancel := context.WithCancel(context.Background())
	bDone := make(chan error, 1)
	go func() {
		_, err := api.QueryRecordInfo(bCtx, "ch-B", devID, devID, now-3600, now, "time", "q-B")
		bDone <- err
	}()
	time.Sleep(80 * time.Millisecond) // 让 B 进入排队
	bCancel()
	select {
	case err := <-bDone:
		if err == nil {
			t.Fatal("B 取消后应返回错误")
		}
		if !strings.Contains(err.Error(), "取消") {
			t.Fatalf("B 的错误应说明请求已取消，实际 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("B 取消后应尽快退出排队")
	}
	if p, ok := GetOpProgress("ch-B", "q-B"); !ok || p.State != "failed" || !strings.Contains(p.LastMsg, "取消") {
		t.Fatalf("B 的进度终态应为 failed 并带取消原因，实际 %+v ok=%v", p, ok)
	}
	if n := func() int { mu.Lock(); defer mu.Unlock(); return sends }(); n != 1 {
		t.Fatalf("B 被取消后不得再发 SIP（当前发送次数 %d，应仍为 A 的 1 次）", n)
	}

	// 释放 A，再跑 C：队列恢复可用
	aCancel()
	<-aDone
	cRecs, cErr := api.QueryRecordInfo(context.Background(), "ch-C", devID, devID, now-3600, now, "time", "q-C")
	if cErr != nil {
		t.Fatalf("C 应正常执行，实际 %v", cErr)
	}
	if cRecs == nil || cRecs.QueryID != "q-C" {
		t.Fatalf("C 结果异常: %+v", cRecs)
	}
	if n := func() int { mu.Lock(); defer mu.Unlock(); return sends }(); n != 2 {
		t.Fatalf("C 应正常发出一次 SIP（总发送次数 2），实际 %d", n)
	}
}

// TestQueryRecordInfoSpanTooLarge 回归（评审 #85 三次-3）：查询跨度超过上限快速返回 400，不进入队列/不发 SIP。
func TestQueryRecordInfoSpanTooLarge(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()
	_, err := api.QueryRecordInfo(context.Background(), "ch1", "dev1", "dev1", now, now+int64(MaxRecordQuerySpan/time.Second)+1, "time", "q-span")
	ri, ok := err.(reason.ErrorInfoer)
	if !ok || ri.GetHTTPCode() != 400 || !strings.Contains(ri.GetMessage(), "跨度") {
		t.Fatalf("超出最大跨度应返回带 msg 的 400 reason 错误，实际 %v", err)
	}
}

// TestQueryRecordInfoCanceledContext 入口已取消的请求不得占用队列或发 SIP（直接返回取消错误）。
func TestQueryRecordInfoCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()
	_, err := api.QueryRecordInfo(ctx, "ch1", "dev1", "dev1", now-3600, now, "time", "q-canceled")
	if err == nil || !strings.Contains(err.Error(), "取消") {
		t.Fatalf("已取消的请求应返回取消错误，实际 %v", err)
	}
}
