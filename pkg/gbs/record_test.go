package gbs

import (
	"context"
	"errors"
	"fmt"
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

// newTestRecordList 构造并登记一次在途录像查询（与 QueryRecordInfo 内部构造一致）
func newTestRecordList(t *testing.T, deviceID, targetID, channelUID string, sn int, s, e int64) *recordList {
	t.Helper()
	info := &recordList{
		deviceID: deviceID, targetID: targetID, channelUID: channelUID, sn: sn,
		done: make(chan struct{}), s: s, e: e,
		l: new(sync.Mutex), seen: make(map[string]struct{}),
	}
	_recordQueries.register(info)
	t.Cleanup(func() { _recordQueries.remove(info) })
	return info
}

func TestAggregateRecordInfo(t *testing.T) {
	const devID = "34020000001320060101"
	const sn = 123456
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	end := start + 2*3600

	newTestRecordList(t, devID, devID, "ch-dev", sn, start, end)

	// 未注册查询的回复（SN 不存在）不应触发完成，也不能被兜底到唯一在途查询
	unknown := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 999999, DeviceID: "other", SumNum: 1}
	if _, complete := aggregateRecordInfo(devID, unknown); complete {
		t.Fatal("未注册的查询不应返回 complete")
	}

	// 第一帧：未收齐
	msg1 := &MessageRecordInfoResponse{
		CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T01:00:00"}},
	}
	if _, complete := aggregateRecordInfo(devID, msg1); complete {
		t.Fatal("第一帧（1/2）不应返回 complete")
	}

	// 第二帧：收齐，连续时段应合并为 1 段
	msg2 := &MessageRecordInfoResponse{
		CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2,
		Item: []RecordItem{{StartTime: "2026-12-01T01:00:00", EndTime: "2026-12-01T02:00:00"}},
	}
	records, complete := aggregateRecordInfo(devID, msg2)
	if !complete || records == nil {
		t.Fatal("第二帧（2/2）应返回 complete 与结果")
	}
	if records.TimeNum != 1 {
		t.Fatalf("连续时段 [00:00,01:00]+[01:00,02:00] 应合并为 1 段，实际 %d 段", records.TimeNum)
	}
	if records.DayTotal != 1 {
		t.Fatalf("应只含 1 天，实际 %d", records.DayTotal)
	}
}

// TestAggregateRecordInfoDedupRetransmit 验证 UDP 重传同一 RecordInfo 帧时
// 不会重复计数、不会提前「收齐」。回归测试：修复前重传帧会使 num 翻倍并误判完成。
func TestAggregateRecordInfoDedupRetransmit(t *testing.T) {
	const devID = "34020000001320060101"
	const sn = 654321
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	end := start + 3*3600

	info := newTestRecordList(t, devID, devID, "ch-dev", sn, start, end)

	item1 := RecordItem{DeviceID: devID, StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T01:00:00", FilePath: "/a.mp4"}
	item2 := RecordItem{DeviceID: devID, StartTime: "2026-12-01T02:00:00", EndTime: "2026-12-01T03:00:00", FilePath: "/b.mp4"}

	frameA := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2, Item: []RecordItem{item1}}
	if _, complete := aggregateRecordInfo(devID, frameA); complete {
		t.Fatal("1/2 不应 complete")
	}
	// 重传同一帧（UDP 重传）：去重后 num 仍为 1，不得提前 complete
	if _, complete := aggregateRecordInfo(devID, frameA); complete {
		t.Fatal("重传帧不应因重复计数而提前 complete")
	}
	if info.num != 1 {
		t.Fatalf("重传去重后 num 应为 1，实际 %d", info.num)
	}

	// 第二帧（不同条目）：收齐 2 条
	frameB := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2, Item: []RecordItem{item2}}
	records, complete := aggregateRecordInfo(devID, frameB)
	if !complete || records == nil {
		t.Fatal("收齐 2 条后应 complete 并返回结果")
	}
	if info.num != 2 {
		t.Fatalf("去重后 num 应为 2，实际 %d", info.num)
	}
	// item1[00,01] 与 item2[02,03] 不连续，应为 2 段
	if records.TimeNum != 2 {
		t.Fatalf("应为 2 段（不连续时段），实际 %d", records.TimeNum)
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
		// 第一天段止于 23:59:59，第二天段始于 00:00
		if res.Data[0].Items[0].End != day(2026, 12, 1, 23, 59, 59) {
			t.Fatalf("第一天段应止于 23:59:59，实际 %d", res.Data[0].Items[0].End)
		}
		if res.Data[1].Items[0].Start != day(2026, 12, 2, 0, 0, 0) {
			t.Fatalf("第二天段应始于 00:00，实际 %d", res.Data[1].Items[0].Start)
		}
	})
}

// TestAggregateRecordInfoDualNVRConcurrent 回归：两台 NVR 并发录像查询（同通道号/同 SN 碰撞）
// 各自回复只能落到自己的查询，不会串结果；此前 SN-only/单在途兜底会把结果配错。
func TestAggregateRecordInfoDualNVRConcurrent(t *testing.T) {
	const nvrA = "34020000001320000001"
	const nvrB = "34020000001320000002"
	// 刻意用同一 SN 模拟两台设备随机数与碰撞（或缓存重放）
	const sn = 555555
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	end := start + 3600

	infoA := newTestRecordList(t, nvrA, nvrA+"13200001", "chA", sn, start, end)
	infoB := newTestRecordList(t, nvrB, nvrB+"13200002", "chB", sn, start, end)

	// A 的回复（来自 nvrA）
	msgA := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: infoA.targetID, SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:30:00"}}}
	rA, complete := aggregateRecordInfo(nvrA, msgA)
	if !complete || rA == nil {
		t.Fatal("A 的完整回复应完成 A 查询")
	}
	if rA.DayTotal != 1 {
		t.Fatalf("A 结果天数错误: %d", rA.DayTotal)
	}
	if infoA.num != 1 || infoB.num != 0 {
		t.Fatalf("A 回复不得计入 B：A=%d B=%d", infoA.num, infoB.num)
	}
	if sliceDone(infoB) {
		t.Fatal("B 不应因 A 的回复收齐")
	}

	// B 的回复（来自 nvrB），完成 B 且内容独立
	msgB := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: infoB.targetID, SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:30:00", EndTime: "2026-12-01T01:00:00"}}}
	rB, complete := aggregateRecordInfo(nvrB, msgB)
	if !complete || rB == nil {
		t.Fatal("B 的回复应完成 B 查询")
	}
	if len(rB.Data) != 1 || len(rB.Data[0].Items) != 1 {
		t.Fatalf("B 结果内容错误: %+v", rB)
	}
	if !sliceDone(infoB) {
		t.Fatal("B 查询收齐后应关闭 done")
	}
}

// sliceDone 切片收齐信号是否已关闭（测试用）
func sliceDone(info *recordList) bool {
	select {
	case <-info.done:
		return true
	default:
		return false
	}
}

// TestAggregateRecordInfoRejectsForeignKey 回归：Sender/DeviceID 不属于该查询的回复必须丢弃，
// 即使平台只有唯一在途查询（移除「全局仅剩一个在途查询」兜底后不得再接受）。
func TestAggregateRecordInfoRejectsForeignKey(t *testing.T) {
	const devID = "34020000001320000001"
	const sn = 777777
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	info := newTestRecordList(t, devID, devID, "ch-dev", sn, start, start+3600)

	// 他设备伪造/串扰回复（sender 不同）
	fromOther := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:10:00"}}}
	if _, complete := aggregateRecordInfo("34020000001320000009", fromOther); complete {
		t.Fatal("其他设备的回复不得被接受")
	}
	// 同设备但 DeviceID 属于其他通道的回复也不接受
	wrongTarget := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: "34020000001320099999", SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:10:00"}}}
	if _, complete := aggregateRecordInfo(devID, wrongTarget); complete {
		t.Fatal("回复 DeviceID 不属于查询目标通道时不得被接受")
	}
	if info.num != 0 {
		t.Fatalf("被拒回复不得计入聚合，实际 num=%d", info.num)
	}
}

// TestAggregateRecordInfoLateReply 回归：查询已移除（超时/完成后）的迟到回复不得再匹配任何查询。
func TestAggregateRecordInfoLateReply(t *testing.T) {
	const devID = "34020000001320000001"
	const sn = 888888
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	info := newTestRecordList(t, devID, devID, "ch-dev", sn, start, start+3600)
	_recordQueries.remove(info)

	// 迟到的迟到回复
	late := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:10:00"}}}
	if _, complete := aggregateRecordInfo(devID, late); complete {
		t.Fatal("查询结束后的迟到回复不应被接受")
	}
	// 再登记另一台设备的新查询，迟到回复也不得串给它
	other := newTestRecordList(t, "34020000001320000002", "34020000001320000002", "ch-other", 999999, start, start+3600)
	if _, complete := aggregateRecordInfo(devID, late); complete {
		t.Fatal("迟到回复不得匹配其他设备的新查询")
	}
	if other.num != 0 {
		t.Fatalf("其他查询不得收到迟到数据: num=%d", other.num)
	}
}

// TestAggregateRecordInfoParentDeviceEcho 兼容：NVR 子通道查询时设备回复把 DeviceID 回填为
// 父设备编码（而非通道编码）仍应正常聚合。
func TestAggregateRecordInfoParentDeviceEcho(t *testing.T) {
	const nvr = "34020000001320000001"
	const child = nvr + "13200005"
	const sn = 424242
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	info := newTestRecordList(t, nvr, child, "ch-child", sn, start, start+3600)

	reply := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: nvr, SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:20:00"}}}
	if _, complete := aggregateRecordInfo(nvr, reply); !complete {
		t.Fatal("父设备回填的回复应被接受并完成查询")
	}
	if info.num != 1 {
		t.Fatalf("num 应为 1，实际 %d", info.num)
	}
}

// ===== 长窗切片、类型对齐与部分结果 =====

// TestRecordSliceRanges 惰性分片：按 count 逐片计算区间，不预分配全部区间；
// 区间连续、相邻片首尾相接、每片不超过窗口、末片对齐窗口末尾。
func TestRecordSliceRanges(t *testing.T) {
	day := int64(24 * 3600)
	if n := recordSliceCount(0, 3*day); n != 1 {
		t.Fatalf("3 天短窗口应为 1 片，实际 %d", n)
	}
	if seg := recordSliceAt(0, 3*day, 0); seg.s != 0 || seg.e != 3*day {
		t.Fatalf("短窗口分片区间错误: %+v", seg)
	}
	n := recordSliceCount(0, 7*day)
	if n != 3 {
		t.Fatalf("7 天应拆 3 片, got %d", n)
	}
	prevEnd := int64(0)
	for i := 0; i < n; i++ {
		s := recordSliceAt(0, 7*day, i)
		if s.e-s.s > int64(recordSliceWindow/time.Second) || s.e <= s.s {
			t.Fatalf("分片 %d 长度非法: %+v", i, s)
		}
		if i > 0 && s.s != prevEnd {
			t.Fatalf("分片不连续: prevEnd=%d -> %+v", prevEnd, s)
		}
		prevEnd = s.e
	}
	if last := recordSliceAt(0, 7*day, n-1); last.e != 7*day {
		t.Fatalf("末片未对齐窗口末尾: %+v", last)
	}
	if recordSliceCount(10, 10) != 0 {
		t.Fatal("空窗口不应产生分片")
	}
	// 极端长窗口（10 年 = 3650 天）只算数量，不预分配：ceil(3650/3) = 1217 片
	if n := recordSliceCount(0, 10*365*day); n != 1217 {
		t.Fatalf("10 年应为 1217 片，实际 %d", n)
	}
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

// TestRecordAggregateCrossSlice 跨分片结果去重与计数汇总：
// 分片收口（mergeSlice）后条目并入总集；跨分片重复条目只计一次；
// 进度记在 query_id 名下（与分片 SIP SN 无关）。
func TestRecordAggregateCrossSlice(t *testing.T) {
	const devID = "34020000001320060101"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	end := start + 8*24*3600
	agg := newRecordAggregate("uidAgg", "111111", 2)

	progressInit("uidAgg", devID, &opProgress{QueryID: "111111", Op: "recordinfo", State: "queued"})

	info1 := &recordList{deviceID: devID, targetID: devID, channelUID: "uidAgg", queryID: "111111", agg: agg, sn: 101,
		done: make(chan struct{}), s: start, e: end, l: new(sync.Mutex), seen: make(map[string]struct{})}
	_recordQueries.register(info1)
	defer _recordQueries.remove(info1)
	item1 := RecordItem{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T01:00:00", FilePath: "/a.mp4"}
	item2 := RecordItem{StartTime: "2026-12-02T00:00:00", EndTime: "2026-12-02T01:00:00", FilePath: "/b.mp4"}
	if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 101, DeviceID: devID, SumNum: 3, Item: []RecordItem{item1, item2}}); c {
		t.Fatal("2/3 不应 complete")
	}
	if info1.lastSum != 3 {
		t.Fatalf("lastSum 应为 3，实际 %d", info1.lastSum)
	}
	// 模拟分片 1 超时：条目并入总集
	agg.mergeSlice(info1)
	if agg.received != 2 || agg.sumNum != 3 {
		t.Fatalf("merge 后 received/sumNum 应为 2/3，实际 %d/%d", agg.received, agg.sumNum)
	}
	// 帧到达即更新进度（记在 query_id 名下而不是分片 sn），分片收口后保留累计口径
	if p, ok := GetOpProgress("uidAgg", "111111"); !ok || p.Pages != 1 || p.Items != 2 || p.SumNum != 3 {
		t.Fatalf("query_id 进度未按帧更新: %+v", p)
	}

	info2 := &recordList{deviceID: devID, targetID: devID, channelUID: "uidAgg", queryID: "111111", agg: agg, sn: 102,
		done: make(chan struct{}), s: start, e: end, l: new(sync.Mutex), seen: make(map[string]struct{})}
	_recordQueries.register(info2)
	defer _recordQueries.remove(info2)
	item3 := RecordItem{StartTime: "2026-12-03T00:00:00", EndTime: "2026-12-03T01:00:00", FilePath: "/c.mp4"}
	// 分片 2 自己声明 2 条、收到 2 条（含与分片 1 重复的 item1）：本片收齐只按本片计数判断
	if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 102, DeviceID: devID, SumNum: 2, Item: []RecordItem{item1, item3}}); !c {
		t.Fatal("分片 2 收到 2/2 应在本片判定收齐")
	}
	agg.mergeSlice(info2)
	if agg.received != 3 || agg.sumNum != 5 {
		t.Fatalf("跨片去重后应为 3/5，实际 %d/%d", agg.received, agg.sumNum)
	}
	agg.done, agg.partial = 1, true
	agg.note = "partial"
	rec := agg.build()
	if rec.QueryID != "111111" || !rec.Partial || rec.Received != 3 || rec.SumNum != 5 {
		t.Fatalf("build 字段错误: %+v", rec)
	}
	if rec.DayTotal != 3 {
		t.Fatalf("应含 3 天，实际 %d", rec.DayTotal)
	}
}

// TestAggregateRecordInfoEmptySumNum 国标附录 M：设备无录像时回 SumNum=0 空响应，
// 必须视为收齐（返回空结果）而不是挂到超时。回归：修复前该响应永不 complete。
func TestAggregateRecordInfoEmptySumNum(t *testing.T) {
	const devID = "34020000001320060101"
	start := time.Date(2026, 12, 27, 0, 0, 0, 0, time.Local).Unix()
	newTestRecordList(t, devID, devID, "ch-empty", 555001, start, start+3600)
	rec, complete := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 555001, DeviceID: devID, SumNum: 0})
	if !complete || rec == nil {
		t.Fatal("SumNum=0 空响应应视为收齐")
	}
	if rec.DayTotal != 0 || rec.TimeNum != 0 {
		t.Fatalf("应为空结果，实际 %+v", rec)
	}
}

// TestTransRecordListTypeMerge 录像类型透传与按类型合并：
// 相邻时段仅类型相同才合并（前端按类型分段着色，不同类型合并会吞掉颜色边界）；
// 跨天拆分后每一段都要保留原类型。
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

// TestRecordAggregateBoundaryFileAcrossSlices 回归（评审 #85-1）：
// 一个录像文件横跨两个分片窗口的边界时，设备在两次检索中都回该完整文件；
// 分片按各自窗口裁剪后再做整次检索的结果去重，后半段不能因指纹相同被丢掉。
func TestRecordAggregateBoundaryFileAcrossSlices(t *testing.T) {
	const devID = "34020000001320060101"
	b := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local).Unix() // 分片边界（取非零点，避免跨天拆分干扰断言）
	win1s, win1e := b-6*3600, b
	win2s, win2e := b, b+6*3600
	agg := newRecordAggregate("", "", 2)

	// 设备两次都返回同一个完整文件 [b-1h, b+1h]
	item := RecordItem{StartTime: time.Unix(b-3600, 0).In(time.Local).Format("2006-01-02T15:04:05"),
		EndTime: time.Unix(b+3600, 0).In(time.Local).Format("2006-01-02T15:04:05"), FilePath: "/boundary.mp4", Type: "time"}
	frame := func(sn int) *MessageRecordInfoResponse {
		return &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 1, Item: []RecordItem{item}}
	}

	i1 := &recordList{deviceID: devID, targetID: devID, channelUID: "chB1", queryID: "777001", sn: 401,
		done: make(chan struct{}), s: win1s, e: win1e, l: new(sync.Mutex), seen: make(map[string]struct{})}
	_recordQueries.register(i1)
	defer _recordQueries.remove(i1)
	if _, c := aggregateRecordInfo(devID, frame(401)); !c {
		t.Fatal("分片 1 应在本片判收齐")
	}
	agg.mergeSlice(i1)

	i2 := &recordList{deviceID: devID, targetID: devID, channelUID: "chB1", queryID: "777001", sn: 402,
		done: make(chan struct{}), s: win2s, e: win2e, l: new(sync.Mutex), seen: make(map[string]struct{})}
	_recordQueries.register(i2)
	defer _recordQueries.remove(i2)
	if _, c := aggregateRecordInfo(devID, frame(402)); !c {
		t.Fatal("分片 2 应在本片判收齐（同一条目在分片 2 的指纹不被分片 1 去重影响）")
	}
	agg.mergeSlice(i2)

	if agg.received != 2 || agg.sumNum != 2 {
		t.Fatalf("两片各裁剪出一段，received/sumNum 应为 2/2，实际 %d/%d", agg.received, agg.sumNum)
	}
	rec := agg.build()
	if rec.DayTotal != 1 || rec.TimeNum != 1 {
		t.Fatalf("裁剪后的两段首尾相接应合并回一段，实际 %d 天 %d 段", rec.DayTotal, rec.TimeNum)
	}
	it := rec.Data[0].Items[0]
	if it.Start != b-3600 || it.End != b+3600 {
		t.Fatalf("合并后应覆盖完整文件 [%d,%d]，实际 [%d,%d]", b-3600, b+3600, it.Start, it.End)
	}
}

// TestRecordSliceComplete 回归（评审 #85-4）：已知总数后到达的空 SumNum=0 响应不得覆盖已知总数。
func TestRecordSliceComplete(t *testing.T) {
	devID := "34020000001320060101"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	newSlice := func(sn int) *recordList {
		info := &recordList{deviceID: devID, targetID: devID, channelUID: "chC", queryID: "888001", sn: sn,
			done: make(chan struct{}), s: start, e: start + 3600, l: new(sync.Mutex), seen: make(map[string]struct{})}
		_recordQueries.register(info)
		return info
	}
	item := RecordItem{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:30:00", FilePath: "/x.mp4"}
	item2 := RecordItem{StartTime: "2026-12-01T00:30:00", EndTime: "2026-12-01T01:00:00", FilePath: "/y.mp4"}

	t.Run("已知2条收到1条后来空响应不得提前收齐", func(t *testing.T) {
		info := newSlice(501)
		defer _recordQueries.remove(info)
		if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 501, DeviceID: devID, SumNum: 2, Item: []RecordItem{item}}); c {
			t.Fatal("1/2 不应收齐")
		}
		if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 501, DeviceID: devID, SumNum: 0}); c {
			t.Fatal("已知 SumNum=2 后到达的空 SumNum=0 响应不得判定收齐")
		}
		if info.lastSum != 2 {
			t.Fatalf("已知总数应保持 2，实际 %d", info.lastSum)
		}
		if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 501, DeviceID: devID, SumNum: 2, Item: []RecordItem{item2}}); !c {
			t.Fatal("收满 2/2 应收齐")
		}
	})
	t.Run("首帧即空响应视为国标空目录", func(t *testing.T) {
		info := newSlice(502)
		defer _recordQueries.remove(info)
		if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 502, DeviceID: devID, SumNum: 0}); !c {
			t.Fatal("SumNum=0 空响应应视为空目录收齐")
		}
	})
	t.Run("有条目却从未声明总数不猜收齐", func(t *testing.T) {
		info := newSlice(503)
		defer _recordQueries.remove(info)
		if _, c := aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 503, DeviceID: devID, SumNum: 0, Item: []RecordItem{item}}); c {
			t.Fatal("设备违规（有条目但 SumNum=0）不应判定收齐")
		}
	})
}

// TestAggregateRecordInfoConcurrentSlices 回归（评审 #85-2）：
// 旧分片的迟到帧与新分片的帧并发到达时，分片状态各归各的锁保护、无共享集合，
// 配合 -race 必须无数据竞争；收口后的迟到帧被丢弃。
func TestAggregateRecordInfoConcurrentSlices(t *testing.T) {
	const devID = "34020000001320060101"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	agg := &recordAggregate{seen: make(map[string]struct{}), slices: 2}

	mk := func(sn int, s, e int64) *recordList {
		info := &recordList{deviceID: devID, targetID: devID, channelUID: "chConc", queryID: "999001", sn: sn,
			done: make(chan struct{}), s: s, e: e, l: new(sync.Mutex), seen: make(map[string]struct{})}
		_recordQueries.register(info)
		t.Cleanup(func() { _recordQueries.remove(info) })
		return info
	}
	i1 := mk(601, start, start+3600)
	i2 := mk(602, start+3600, start+7200)

	var wg sync.WaitGroup
	for _, info := range []*recordList{i1, i2} {
		info := info
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 50; k++ {
				it := RecordItem{
					StartTime: time.Unix(info.s+int64(k), 0).In(time.Local).Format("2006-01-02T15:04:05"),
					EndTime:   time.Unix(info.s+int64(k)+1, 0).In(time.Local).Format("2006-01-02T15:04:05"),
					FilePath:  fmt.Sprintf("/%d.mp4", k),
				}
				aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: info.sn, DeviceID: devID, SumNum: 50, Item: []RecordItem{it}})
			}
		}()
	}
	wg.Wait()
	agg.mergeSlice(i1)
	agg.mergeSlice(i2)

	// 收口后的迟到帧必须被丢弃
	late := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 601, DeviceID: devID, SumNum: 50,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T00:10:00", FilePath: "/late.mp4"}}}
	if _, c := aggregateRecordInfo(devID, late); c {
		t.Fatal("已收口分片的迟到帧不得被接受")
	}
	if got := len(agg.data); got != 100 {
		t.Fatalf("两片各 50 条应全部并入，实际 %d", got)
	}
}

// TestProgressLiveCounts 回归（评审 #85 二次-2）：帧到达即更新当前分片的实时计数，
// 并叠加已完成分片的累计；单日/单分片检索期间也能看到真实条目接收比例（此前只在分片收口才更新）。
func TestProgressLiveCounts(t *testing.T) {
	const devID = "34020000001320060102"
	const ch, qid = "chLive", "q-live"
	prev := opProgressStore
	opProgressStore = &progressRegistry{entries: make(map[string]*progressEntry)}
	t.Cleanup(func() { opProgressStore = prev })

	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	agg := newRecordAggregate(ch, qid, 2)
	if !progressInit(ch, devID, &opProgress{QueryID: qid, Op: "recordinfo", State: "queued"}) {
		t.Fatal("登记进度失败")
	}

	newSlice := func(sn int, s, e int64) *recordList {
		info := &recordList{deviceID: devID, targetID: devID, channelUID: ch, queryID: qid, agg: agg, sn: sn,
			done: make(chan struct{}), s: s, e: e, l: new(sync.Mutex), seen: make(map[string]struct{})}
		_recordQueries.register(info)
		t.Cleanup(func() { _recordQueries.remove(info) })
		agg.beginSlice()
		return info
	}
	it := func(dayOffset int, name string) RecordItem {
		ts := time.Unix(start+int64(dayOffset), 0).In(time.Local).Format("2006-01-02T15:04:05")
		end := time.Unix(start+int64(dayOffset)+1800, 0).In(time.Local).Format("2006-01-02T15:04:05")
		return RecordItem{StartTime: ts, EndTime: end, FilePath: name}
	}

	// 分片 1：声明 2 条，先收到 1 条 —— 进度必须立刻显示 1/2，无需等分片收口
	i1 := newSlice(701, start, start+3600)
	before := time.Now()
	aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 701, DeviceID: devID, SumNum: 2, Item: []RecordItem{it(0, "/1.mp4")}})
	if d := time.Since(before); d > time.Second {
		t.Fatalf("单帧处理耗时异常: %s", d)
	}
	p, ok := GetOpProgress(ch, qid)
	if !ok || p.State != "responding" || p.Items != 1 || p.SumNum != 2 || p.Pages != 1 {
		t.Fatalf("帧到达后应实时更新为 responding 1/2 pages=1，实际 %+v ok=%v", p, ok)
	}
	// 补齐第 2 条并收口分片 1
	aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 701, DeviceID: devID, SumNum: 2, Item: []RecordItem{it(1800, "/2.mp4")}})
	agg.mergeSlice(i1)
	if pp, _ := GetOpProgress(ch, qid); pp.Items != 2 || pp.SumNum != 2 {
		t.Fatalf("分片 1 收口后进度应为 2/2，实际 %+v", pp)
	}

	// 分片 2：声明 3 条，先收到 1 条 —— 进度应显示「已完成分片累计 2/2 + 当前分片 1/3」= 3/5
	i2 := newSlice(702, start+3600, start+7200)
	aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 702, DeviceID: devID, SumNum: 3, Item: []RecordItem{it(3600, "/3.mp4")}})
	p2, _ := GetOpProgress(ch, qid)
	if p2.Items != 3 || p2.SumNum != 5 {
		t.Fatalf("当前分片实时计数应叠加已完成分片，期望 3/5，实际 %+v", p2)
	}
	agg.mergeSlice(i2)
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
	sendRecordInfoRequest = func(srv *Server, d *Device, targetID string, sn int, start, end int64, recType string) error {
		go func() {
			time.Sleep(20 * time.Millisecond)
			it := RecordItem{
				StartTime: time.Unix(now-1800, 0).In(time.Local).Format("2006-01-02T15:04:05"),
				EndTime:   time.Unix(now-1200, 0).In(time.Local).Format("2006-01-02T15:04:05"),
				FilePath:  "/slow-1.mp4",
			}
			aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2, Item: []RecordItem{it}})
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
	sendRecordInfoRequest = func(srv *Server, d *Device, targetID string, sn int, start, end int64, recType string) error {
		mu.Lock()
		sends++
		n := sends
		mu.Unlock()
		sent <- struct{}{}
		if n == 2 { // C（第二次真正发出的请求）立即回空目录
			aggregateRecordInfo(devID, &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 0})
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
