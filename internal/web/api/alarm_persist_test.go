package api

import (
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/gowvp/owl/internal/core/gbalarm/stores/gbalarmdb"
	"github.com/gowvp/owl/internal/core/metadata"
	"github.com/gowvp/owl/pkg/gbs"
	"gorm.io/gorm"
)

// 入队成功 = 写库已提交：enqueue 返回 nil 之前报警必须已能在库里查到。
func TestAlarmEnqueueConfirmsPersistence(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	sent := 0
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) { sent++ })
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
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) { sent++ })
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
	n := newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) {})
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

// 老库升级场景：库里已有 90 天前的历史告警、没有任何保留策略配置，启动清理不得删除。
func TestLegacyDatabaseUpgradeKeepsOldAlarms(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	// 旧库只有 gb_alarms 表，还没有 metadatas 策略记录
	if err := db.AutoMigrate(new(gbalarm.GBAlarm)); err != nil {
		t.Fatal(err)
	}
	old := &gbalarm.GBAlarm{DeviceID: "d-old", AlarmPriority: "4", AlarmMethod: "5"}
	if err := db.Create(old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&gbalarm.GBAlarm{}).Where("id = ?", old.ID).Update("created_at", time.Now().AddDate(0, 0, -90)).Error; err != nil {
		t.Fatal(err)
	}

	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	// 没有 metadatas 表：读取策略失败 → 必须跳过清理
	policy := newAlarmPolicyStore(db, 0)
	if _, didRun := runAlarmCleanupOnce(core, policy); didRun {
		t.Fatal("读取策略失败（无 metadatas 表）时不得执行清理")
	}
	var count int64
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("历史告警不得被删除，实际剩 %d 条", count)
	}

	// metadatas 存在但策略为空/默认：仍不得删除（retention_enabled 默认 false）
	if err := db.AutoMigrate(new(metadata.Metadata)); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&metadata.Metadata{ID: gbalarm.NotifyPolicyID, Ext: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	policy2 := newAlarmPolicyStore(db, 0)
	if _, didRun := runAlarmCleanupOnce(core, policy2); didRun {
		t.Fatal("默认策略（未启用清理）不得执行删除")
	}
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("默认关闭清理时历史告警不得被删除，实际 %d", count)
	}

	// 旧版前端只写了 retain_days 没有启用开关：依然不得删除
	db.Model(&metadata.Metadata{}).Where("id = ?", gbalarm.NotifyPolicyID).Update("ext", `{"retain_days":7}`)
	policyOld := newAlarmPolicyStore(db, 0)
	if _, didRun := runAlarmCleanupOnce(core, policyOld); didRun {
		t.Fatal("只写 retain_days 的旧配置不得启用清理")
	}
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("旧配置下历史告警不得被删除，实际 %d", count)
	}

	// 管理员显式启用后按天数清理
	db.Model(&metadata.Metadata{}).Where("id = ?", gbalarm.NotifyPolicyID).Update("ext", `{"retention_enabled":true,"retain_days":30}`)
	policy3 := newAlarmPolicyStore(db, 0)
	n, didRun := runAlarmCleanupOnce(core, policy3)
	if !didRun || n != 1 {
		t.Fatalf("显式启用后应删除 1 条过期告警，实际 didRun=%v n=%d", didRun, n)
	}
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 0 {
		t.Fatalf("显式启用后过期记录应被清理，实际剩 %d", count)
	}
}

// 读取配置失败（库不可用）时清理任务必须跳过，不得按默认策略删数据。
func TestAlarmCleanupSkipsOnPolicyReadFailure(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	old := &gbalarm.GBAlarm{DeviceID: "d1", AlarmPriority: "4", AlarmMethod: "5"}
	if err := db.Create(old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&gbalarm.GBAlarm{}).Where("id = ?", old.ID).Update("created_at", time.Now().AddDate(0, 0, -90)).Error; err != nil {
		t.Fatal(err)
	}
	policy := newAlarmPolicyStore(db, 0)
	// 先写一个显式启用清理的策略，再让读取失败：防止把「没启用」误当成通过
	if err := db.Create(&metadata.Metadata{ID: gbalarm.NotifyPolicyID, Ext: `{"retention_enabled":true,"retain_days":30}`}).Error; err != nil {
		t.Fatal(err)
	}
	policy = newAlarmPolicyStore(db, 0)
	if _, didRun := runAlarmCleanupOnce(core, policy); !didRun {
		t.Fatal("启用清理后首轮应执行")
	}
	// 重新插入一条过期记录并模拟读取失败
	old2 := &gbalarm.GBAlarm{DeviceID: "d2", AlarmPriority: "4", AlarmMethod: "5"}
	db.Create(old2)
	db.Model(&gbalarm.GBAlarm{}).Where("id = ?", old2.ID).Update("created_at", time.Now().AddDate(0, 0, -90))
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, didRun := runAlarmCleanupOnce(core, policy); didRun {
		t.Fatal("读取策略失败时清理任务必须跳过")
	}
}
