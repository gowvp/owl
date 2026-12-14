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
	_, err := api.QueryRecordInfo("dev1", "dev1", now, now, "time")
	if !errors.Is(err, ErrRecordRangeInvalid) {
		t.Fatalf("end<=start 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
	_, err = api.QueryRecordInfo("dev1", "dev1", now+3600, now, "time")
	if !errors.Is(err, ErrRecordRangeInvalid) {
		t.Fatalf("end<start 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
}

func TestQueryRecordInfoDeviceOffline(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()
	_, err := api.QueryRecordInfo("dev1", "dev1", now-3600, now, "time")
	if !errors.Is(err, ErrDeviceOffline) {
		t.Fatalf("设备不存在应返回 ErrDeviceOffline，实际: %v", err)
	}
}

func TestAggregateRecordInfo(t *testing.T) {
	const devID = "34020000001320060101"
	const sn = 123456
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local).Unix()
	end := start + 2*3600

	info := &recordList{resp: make(chan Records, 1), s: start, e: end, l: new(sync.Mutex)}
	_recordList.Store(recordKey(devID, sn), info)
	defer _recordList.Delete(recordKey(devID, sn))

	// 未注册的 key 不应触发完成
	unknown := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: 999999, DeviceID: "other", SumNum: 1}
	if _, complete := aggregateRecordInfo(unknown); complete {
		t.Fatal("未注册的查询不应返回 complete")
	}

	// 第一帧：未收齐
	msg1 := &MessageRecordInfoResponse{
		CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2,
		Item: []RecordItem{{StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T01:00:00"}},
	}
	if _, complete := aggregateRecordInfo(msg1); complete {
		t.Fatal("第一帧（1/2）不应返回 complete")
	}

	// 第二帧：收齐，连续时段应合并为 1 段
	msg2 := &MessageRecordInfoResponse{
		CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2,
		Item: []RecordItem{{StartTime: "2026-12-01T01:00:00", EndTime: "2026-12-01T02:00:00"}},
	}
	records, complete := aggregateRecordInfo(msg2)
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

	info := &recordList{
		resp: make(chan Records, 1), s: start, e: end,
		l: new(sync.Mutex), seen: make(map[string]struct{}),
	}
	_recordList.Store(recordKey(devID, sn), info)
	defer _recordList.Delete(recordKey(devID, sn))

	item1 := RecordItem{DeviceID: devID, StartTime: "2026-12-01T00:00:00", EndTime: "2026-12-01T01:00:00", FilePath: "/a.mp4"}
	item2 := RecordItem{DeviceID: devID, StartTime: "2026-12-01T02:00:00", EndTime: "2026-12-01T03:00:00", FilePath: "/b.mp4"}

	frameA := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2, Item: []RecordItem{item1}}
	if _, complete := aggregateRecordInfo(frameA); complete {
		t.Fatal("1/2 不应 complete")
	}
	// 重传同一帧（UDP 重传）：去重后 num 仍为 1，不得提前 complete
	if _, complete := aggregateRecordInfo(frameA); complete {
		t.Fatal("重传帧不应因重复计数而提前 complete")
	}
	if info.num != 1 {
		t.Fatalf("重传去重后 num 应为 1，实际 %d", info.num)
	}

	// 第二帧（不同条目）：收齐 2 条
	frameB := &MessageRecordInfoResponse{CmdType: "RecordInfo", SN: sn, DeviceID: devID, SumNum: 2, Item: []RecordItem{item2}}
	records, complete := aggregateRecordInfo(frameB)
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
