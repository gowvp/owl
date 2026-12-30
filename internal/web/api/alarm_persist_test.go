package api

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/gowvp/owl/internal/core/gbalarm/stores/gbalarmdb"
	"github.com/gowvp/owl/pkg/gbs"
)

// 入队成功 = 写库已提交：enqueue 返回 nil 之前报警必须已能在库里查到；通知异步发出。
func TestAlarmEnqueueConfirmsPersistence(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	sent := make(chan string, 2)
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(msg, deviceID, name string) { sent <- msg }, nil)
	q := newAlarmPersistQueue(core, db, n, 8)
	defer q.Close()

	if err := q.enqueue(&gbs.AlarmEvent{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmTime: "2026-12-17T15:09:48"}); err != nil {
		t.Fatalf("enqueue 应返回 nil（已写库）: %v", err)
	}
	var count int64
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("enqueue 返回成功时库里必须已有记录，实际 %d", count)
	}
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("写库成功后应异步发出通知")
	}
}

// 写库失败必须如实返回错误（不能入队成功就报成功），且不发送通知。
func TestAlarmEnqueueReportsPersistFailure(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	var sent atomic.Int32
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) { sent.Add(1) }, nil)
	q := newAlarmPersistQueue(core, db, n, 8)
	defer q.Close()

	if err := db.Migrator().DropTable(new(gbalarm.GBAlarm)); err != nil {
		t.Fatal(err)
	}
	err := q.enqueue(&gbs.AlarmEvent{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmTime: "2026-12-17T15:09:48"})
	if err == nil {
		t.Fatal("写库失败时 enqueue 不得返回 nil")
	}
	if sent.Load() != 0 {
		t.Fatalf("写库失败不得发送通知，实际 %d", sent.Load())
	}
}

// 队列关闭后不得再接收事件；Close 必须把已入队事件写完（进程退出不丢告警）。
func TestAlarmQueueDrainsOnClose(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) {}, nil)
	q := newAlarmPersistQueue(core, db, n, 4)

	for i := 0; i < 3; i++ {
		q.mu.RLock()
		select {
		case q.ch <- alarmPersistItem{ev: &gbs.AlarmEvent{DeviceID: "d1", AlarmPriority: "4", AlarmMethod: "5"}, ack: make(chan error, 1)}:
		default:
			q.mu.RUnlock()
			t.Fatal("队列不应提前满")
		}
		q.mu.RUnlock()
	}
	q.Close()
	var count int64
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 3 {
		t.Fatalf("Close 应排空队列并写完 3 条，实际 %d", count)
	}
	if err := q.enqueue(&gbs.AlarmEvent{DeviceID: "d2"}); err == nil {
		t.Fatal("已关闭队列不得再入队成功")
	}
}

// 通知发送阻塞不得拖住设备 ACK（必须在写库成功后立刻返回成功），否则设备会误判失败重发同一报警。
func TestAlarmEnqueueAcksBeforeSlowNotification(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	release := make(chan struct{})
	sent := make(chan struct{}, 1)
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(msg, deviceID, name string) {
		<-release
		sent <- struct{}{}
	}, nil)
	q := newAlarmPersistQueue(core, db, n, 8)
	enqueued := make(chan error, 1)
	go func() {
		enqueued <- q.enqueue(&gbs.AlarmEvent{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmTime: "2026-12-17T15:09:48"})
	}()
	select {
	case err := <-enqueued:
		if err != nil {
			t.Fatalf("通知阻塞不应导致入库失败: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("通知发送阻塞拖住了入库 ACK")
	}
	var count int64
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("入库应已提交，实际 %d", count)
	}
	close(release)
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("通知应异步发出")
	}
	q.Close()
}
