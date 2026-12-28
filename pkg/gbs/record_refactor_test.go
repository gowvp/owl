package gbs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRecordRefactorNoResponseIsEmpty(t *testing.T) {
	oldSend, oldTimeout := sendRecordInfoRequest, recordQueryTimeout
	t.Cleanup(func() { sendRecordInfoRequest = oldSend; recordQueryTimeout = oldTimeout })
	sendRecordInfoRequest = func(context.Context, *Server, *Device, string, int, int64, int64, string) error { return nil }
	recordQueryTimeout = 30 * time.Millisecond
	api := &GB28181API{svr: &Server{memoryStorer: onlineMemoryStorer{dev: &Device{IsOnline: true}}}}
	start := time.Date(2025, 3, 3, 0, 0, 0, 0, time.Local)
	r, err := api.QueryRecordInfo(t.Context(), "ch-empty-test", "dev-empty-test", "target-empty-test", start.Unix(), start.AddDate(0, 0, 3).Unix(), "all", "q-empty")
	if err != nil || r == nil || r.Data == nil || len(r.Data) != 0 || !r.Partial {
		t.Fatalf("timeout should return empty partial list; got %+v err=%v", r, err)
	}
}
func TestRecordRefactorRejectFourCalendarDays(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	start := time.Date(2025, 3, 3, 23, 0, 0, 0, time.Local)
	_, err := api.QueryRecordInfo(context.Background(), "c", "d", "t", start.Unix(), start.AddDate(0, 0, 2).Add(2*time.Hour).Unix(), "all", "q")
	if err == nil || err == ErrDeviceOffline {
		t.Fatalf("four calendar days must reject before device lookup: %v", err)
	}
}
func TestRecordRefactorExclusiveMidnight(t *testing.T) {
	start := time.Date(2025, 3, 3, 0, 0, 0, 0, time.Local)
	r := transRecordList([]recSeg{{start.Unix(), start.AddDate(0, 0, 3).Unix(), "time"}})
	if r.DayTotal != 3 || len(r.Data) != 3 || r.Data[2].Date != "2025-03-05" {
		t.Fatalf("unexpected extra cutoff day: %+v", r)
	}
}

// 对真实查询入口模拟设备网络应答：同设备序列化和不同设备隔离由生产路径控制。
func TestRecordRefactorCollectedAndBoundaries(t *testing.T) {
	oldSend := sendRecordInfoRequest
	t.Cleanup(func() { sendRecordInfoRequest = oldSend })
	const dev = "nvr-real"
	const target = "channel-a"
	start := time.Date(2024, 3, 3, 0, 0, 0, 0, time.Local)
	end := start.AddDate(0, 0, 3)
	sends := 0
	sendRecordInfoRequest = func(ctx context.Context, srv *Server, d *Device, to string, sn int, s, e int64, typ string) error {
		sends++
		if to != target || s != start.Unix() || e != end.Unix() || typ != "alarm" {
			t.Fatalf("wrong outgoing query %s %d %d %s", to, s, e, typ)
		}
		bad := &MessageRecordInfoResponse{SN: sn, DeviceID: "foreign-channel", SumNum: 1, Item: []RecordItem{{DeviceID: "foreign-channel", StartTime: "2024-03-03T01:00:00", EndTime: "2024-03-03T02:00:00"}}}
		if _recordQueries.deliver(dev, bad) || _recordQueries.deliver("foreign-device", &MessageRecordInfoResponse{SN: sn, DeviceID: target}) {
			t.Fatal("foreign response accepted")
		}
		item := RecordItem{DeviceID: target, StartTime: "2024-03-02T23:00:00", EndTime: "2024-03-06T01:00:00", Type: "alarm", FilePath: "/span"}
		frame := &MessageRecordInfoResponse{SN: sn, DeviceID: dev, SumNum: 2, Item: []RecordItem{item}}
		// 300 genuine retransmissions before the synchronous send returns, enough to exercise channel+backlog.
		for i := 0; i < 300; i++ {
			if !_recordQueries.deliver(dev, frame) {
				t.Fatal("valid frame not collected")
			}
		}
		_recordQueries.deliver(dev, &MessageRecordInfoResponse{SN: sn, DeviceID: target, SumNum: 0})
		_recordQueries.deliver(target, &MessageRecordInfoResponse{SN: sn, DeviceID: target, SumNum: 2, Item: []RecordItem{{DeviceID: target, StartTime: "2024-03-06T00:00:00", EndTime: "2024-03-06T02:00:00", FilePath: "/out"}}})
		return nil
	}
	api := &GB28181API{svr: &Server{memoryStorer: onlineMemoryStorer{dev: &Device{IsOnline: true}}}}
	result, err := api.QueryRecordInfo(t.Context(), "platform-channel", dev, target, start.Unix(), end.Unix(), "event", "q-boundaries")
	if err != nil || sends != 1 || result.Partial || result.Received != 2 || result.SumNum != 2 || result.DayTotal != 3 {
		t.Fatalf("unexpected result %+v sends=%d err=%v", result, sends, err)
	}
	if result.Data[0].Items[0].Start != start.Unix() || result.Data[2].Items[0].End != end.Unix() || result.Data[2].Date != "2024-03-05" {
		t.Fatalf("range clipping %+v", result)
	}
	p, ok := GetOpProgress("platform-channel", "q-boundaries")
	if !ok || p.State != "done" || p.Items != 2 || p.Pages != 302 {
		t.Fatalf("progress %+v", p)
	}
}

func TestRecordRefactorRegistryConcurrentIdentity(t *testing.T) {
	q := &recordQueries{entries: make(map[int]*recordQuery), next: 123456}
	a := q.register("nvr-a", "shared", nil)
	b := q.register("nvr-b", "shared", nil)
	if a.sn == b.sn {
		t.Fatal("SN collision")
	}
	if q.deliver("nvr-b", &MessageRecordInfoResponse{SN: a.sn, DeviceID: "shared"}) || q.deliver("nvr-a", &MessageRecordInfoResponse{SN: a.sn, DeviceID: "different"}) {
		t.Fatal("cross device/channel")
	}
	if !q.deliver("nvr-a", &MessageRecordInfoResponse{SN: a.sn, DeviceID: "nvr-a"}) || !q.deliver("nvr-b", &MessageRecordInfoResponse{SN: b.sn, DeviceID: "shared"}) {
		t.Fatal("valid replies rejected")
	}
	q.remove(a)
	if q.deliver("nvr-a", &MessageRecordInfoResponse{SN: a.sn, DeviceID: "shared"}) {
		t.Fatal("late reply accepted")
	}
	if len(b.frames) != 1 {
		t.Fatalf("wrong device channel drained %d", len(b.frames))
	}
	q.remove(b)
}

func TestRecordRefactorSendFailure(t *testing.T) {
	old := sendRecordInfoRequest
	t.Cleanup(func() { sendRecordInfoRequest = old })
	sendRecordInfoRequest = func(ctx context.Context, _ *Server, _ *Device, _ string, _ int, _, _ int64, _ string) error {
		return fmt.Errorf("real send failure")
	}
	api := &GB28181API{svr: &Server{memoryStorer: onlineMemoryStorer{dev: &Device{IsOnline: true}}}}
	now := time.Now()
	r, err := api.QueryRecordInfo(t.Context(), "ch-fail", "nvr-fail", "target", now.Add(-time.Hour).Unix(), now.Unix(), "all", "q-fail")
	if err == nil || r != nil || !strings.Contains(err.Error(), "real send failure") {
		t.Fatalf("incorrect send failure %+v %v", r, err)
	}
}
