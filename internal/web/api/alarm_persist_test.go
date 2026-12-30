package api

import (
	"testing"

	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/gowvp/owl/internal/core/gbalarm/stores/gbalarmdb"
	"github.com/gowvp/owl/pkg/gbs"
)

// 入队成功 = 写库已提交：enqueue 返回 nil 之前报警必须已能在库里查到。
func TestAlarmEnqueueConfirmsPersistence(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	sent := 0
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) { sent++ }, nil)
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
	if sent != 1 {
		t.Fatalf("写库成功后应发通知，实际 %d", sent)
	}
}

// 写库失败必须如实返回错误（不能入队成功就报成功），且不发送通知。
func TestAlarmEnqueueReportsPersistFailure(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	sent := 0
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) { sent++ }, nil)
	q := newAlarmPersistQueue(core, db, n, 8)
	defer q.Close()

	if err := db.Migrator().DropTable(new(gbalarm.GBAlarm)); err != nil {
		t.Fatal(err)
	}
	err := q.enqueue(&gbs.AlarmEvent{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmTime: "2026-12-17T15:09:48"})
	if err == nil {
		t.Fatal("写库失败时 enqueue 不得返回 nil")
	}
	if sent != 0 {
		t.Fatalf("写库失败不得发送通知，实际 %d", sent)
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
