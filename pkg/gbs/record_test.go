package gbs

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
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
	_, err := api.QueryRecordInfo("ch1", "dev1", "dev1", now, now, "time")
	if !errors.Is(err, ErrRecordRangeInvalid) {
		t.Fatalf("end<=start 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
	_, err = api.QueryRecordInfo("ch1", "dev1", "dev1", now+3600, now, "time")
	if !errors.Is(err, ErrRecordRangeInvalid) {
		t.Fatalf("end<start 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
}

func TestQueryRecordInfoDeviceOffline(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()
	_, err := api.QueryRecordInfo("ch1", "dev1", "dev1", now-3600, now, "time")
	if !errors.Is(err, ErrDeviceOffline) {
		t.Fatalf("设备不存在应返回 ErrDeviceOffline，实际: %v", err)
	}
}

// newTestRecordList 构造并登记一次在途录像查询（与 QueryRecordInfo 内部构造一致）
func newTestRecordList(t *testing.T, deviceID, targetID, channelUID string, sn int, s, e int64) *recordList {
	t.Helper()
	info := &recordList{
		deviceID: deviceID, targetID: targetID, channelUID: channelUID, sn: sn,
		resp: make(chan Records, 1), s: s, e: e,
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
		res := transRecordList([][]int64{{s, e}})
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
		res := transRecordList([][]int64{
			{s, s + 3600},
			{s + 3600, s + 7200},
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
		res := transRecordList([][]int64{
			{s, s + 3600},
			{s + 7200, s + 10800},
		})
		if res.DayTotal != 1 || res.TimeNum != 2 {
			t.Fatalf("应为 1 天 2 段，实际 %d 天 %d 段", res.DayTotal, res.TimeNum)
		}
	})

	t.Run("跨天拆分", func(t *testing.T) {
		s := day(2026, 12, 1, 23, 0, 0)
		e := day(2026, 12, 2, 1, 0, 0)
		res := transRecordList([][]int64{{s, e}})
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
	if _, complete := aggregateRecordInfo(nvrA, msgA); !complete {
		t.Fatal("A 的完整回复应完成 A 查询")
	}
	if infoA.num != 1 || infoB.num != 0 {
		t.Fatalf("A 回复不得计入 B：A=%d B=%d", infoA.num, infoB.num)
	}
	select {
	case rA := <-infoA.resp:
		if rA.DayTotal != 1 {
			t.Fatalf("A 结果天数错误: %d", rA.DayTotal)
		}
	default:
		t.Fatal("A 查询未收到投递结果")
	}
	select {
	case <-infoB.resp:
		t.Fatal("B 不应收到 A 的结果")
	default:
	}

	// B 的回复（来自 nvrB），完成 B 且内容独立
	msgB := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: infoB.targetID, SumNum: 1,
		Item: []RecordItem{{StartTime: "2026-12-01T00:30:00", EndTime: "2026-12-01T01:00:00"}}}
	if _, complete := aggregateRecordInfo(nvrB, msgB); !complete {
		t.Fatal("B 的回复应完成 B 查询")
	}
	select {
	case rB := <-infoB.resp:
		if len(rB.Data) != 1 || len(rB.Data[0].Items) != 1 {
			t.Fatalf("B 结果内容错误: %+v", rB)
		}
	default:
		t.Fatal("B 查询未收到投递结果")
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
