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

func alarmTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(new(gbalarm.GBAlarm), new(metadata.Metadata)); err != nil {
		t.Fatal(err)
	}
	return db
}

// 同类报警（同一设备+方式+类型）在合并窗口内只通知一次，下个窗口带出合并条数
func TestAlarmNotifierDedupe(t *testing.T) {
	var sent []string
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	n := newAlarmNotifierForTest(
		func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() },
		func(msg, deviceID, name string) { sent = append(sent, msg) },
		func() time.Time { return now },
	)
	alarm := &gbalarm.GBAlarm{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmType: "2", AlarmTypeParam: "Motion"}
	n.Handle(alarm, "NVR")
	now = now.Add(2 * time.Second)
	n.Handle(alarm, "NVR")
	now = now.Add(2 * time.Second)
	n.Handle(alarm, "NVR")
	if len(sent) != 1 {
		t.Fatalf("窗口内应只通知 1 次，实际 %d: %v", len(sent), sent)
	}
	// 窗口过期后的下一条带出合并数
	now = now.Add(10 * time.Second)
	n.Handle(alarm, "NVR")
	if len(sent) != 2 {
		t.Fatalf("窗口后应再通知 1 次，实际 %d", len(sent))
	}
	if want := "（此前 2 条同类报警已合并）"; !contains(sent[1], want) {
		t.Errorf("汇总应含 %q，实际 %q", want, sent[1])
	}
	// 不同设备/类型互不合并
	other := &gbalarm.GBAlarm{DeviceID: "34020000001320000003", AlarmPriority: "4", AlarmMethod: "5", AlarmType: "2"}
	n.Handle(other, "NVR2")
	if len(sent) != 3 {
		t.Fatalf("不同设备应独立通知，实际 %d", len(sent))
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// 策略生效：关闭开关、级别过滤、静默类型均不通知
func TestAlarmNotifierPolicy(t *testing.T) {
	var sent int
	policy := gbalarm.DefaultNotifyPolicy()
	policy.MutedTypes = []string{"5_2"}
	policy.Priorities = []string{"1"}
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	n := newAlarmNotifierForTest(
		func() gbalarm.NotifyPolicy { return policy },
		func(msg, deviceID, name string) { sent++ },
		func() time.Time { return now },
	)
	n.Handle(&gbalarm.GBAlarm{DeviceID: "d", AlarmPriority: "4", AlarmMethod: "5", AlarmType: "2"}, "")
	n.Handle(&gbalarm.GBAlarm{DeviceID: "d", AlarmPriority: "1", AlarmMethod: "5", AlarmType: "2"}, "")
	if sent != 0 {
		t.Fatalf("级别不符/静默类型不应通知，实际 %d", sent)
	}
	n.Handle(&gbalarm.GBAlarm{DeviceID: "d", AlarmPriority: "1", AlarmMethod: "5", AlarmType: "3"}, "")
	if sent != 1 {
		t.Fatalf("允许的级别+类型应通知 1 次，实际 %d", sent)
	}
	policy.Enabled = false
	now = now.Add(time.Hour)
	n.Handle(&gbalarm.GBAlarm{DeviceID: "d", AlarmPriority: "1", AlarmMethod: "5", AlarmType: "3"}, "")
	if sent != 1 {
		t.Fatalf("关闭开关后不应通知，实际 %d", sent)
	}
}

// 策略存储从 metadatas.gb_alarm_notify 读取 JSON；未配置回落默认；TTL 过期重读
func TestAlarmPolicyStoreReadsMetadata(t *testing.T) {
	db := alarmTestDB(t)
	if err := db.Create(&metadata.Metadata{ID: gbalarm.NotifyPolicyID, Ext: `{"enabled":false,"priorities":["1"],"dedupe_seconds":30,"retain_days":7}`}).Error; err != nil {
		t.Fatal(err)
	}
	s := newAlarmPolicyStore(db, time.Minute)
	p := s.Get()
	if p.Enabled || len(p.Priorities) != 1 || p.DedupeSeconds != 30 || p.RetainDays != 7 {
		t.Fatalf("应读取 metadata 策略，实际 %+v", p)
	}
	// 保存新策略 + ttl=0 立即生效
	if err := db.Model(&metadata.Metadata{}).Where("id = ?", gbalarm.NotifyPolicyID).Update("ext", `{"enabled":true,"quiet_start":"22:00","quiet_end":"07:00"}`).Error; err != nil {
		t.Fatal(err)
	}
	s.ttl = 0
	p = s.Get()
	if !p.Enabled || p.QuietStart != "22:00" || p.QuietEnd != "07:00" {
		t.Fatalf("应重新读取策略，实际 %+v", p)
	}
}

// 未配置策略时回落默认（不报错）；默认不启用历史告警清理
func TestAlarmPolicyStoreDefault(t *testing.T) {
	db := alarmTestDB(t)
	s := newAlarmPolicyStore(db, time.Minute)
	p := s.Get()
	if !p.Enabled || p.RetentionEnabled || p.RetainDays != 30 {
		t.Fatalf("未配置应回落默认策略（清理关闭），实际 %+v", p)
	}
	if _, enabled := p.ShouldCleanup(); enabled {
		t.Fatal("默认不得启用清理")
	}
}

// 队列满时 enqueue 返回错误（调用方回送 ERROR 让设备重发）
func TestAlarmPersistQueueFull(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	q := &alarmPersistQueue{
		ch:   make(chan alarmPersistItem, 1),
		core: core, db: db,
		notifier: newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) {}),
		done:     make(chan struct{}),
	}
	// 未启动 worker：第一项进入缓冲，第二项满
	q.mu.RLock()
	select {
	case q.ch <- alarmPersistItem{ev: &gbs.AlarmEvent{DeviceID: "d1"}, ack: make(chan error, 1)}:
	default:
		q.mu.RUnlock()
		t.Fatal("测试前提错误：缓冲应能容纳第一项")
	}
	q.mu.RUnlock()
	if err := q.enqueue(&gbs.AlarmEvent{DeviceID: "d2"}); err == nil {
		t.Fatal("队列满应返回错误（回送 ERROR 让设备重发）")
	}
}

// gb_alarms 按时间清理（保留策略）
func TestGBAlarmDeleteBefore(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	old := &gbalarm.GBAlarm{DeviceID: "d1", AlarmPriority: "4", AlarmMethod: "5"}
	if err := db.Create(old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&gbalarm.GBAlarm{}).Where("id = ?", old.ID).Update("created_at", time.Now().AddDate(0, 0, -40)).Error; err != nil {
		t.Fatal(err)
	}
	fresh := &gbalarm.GBAlarm{DeviceID: "d2", AlarmPriority: "4", AlarmMethod: "5"}
	if err := db.Create(fresh).Error; err != nil {
		t.Fatal(err)
	}
	n, err := core.DeleteBefore(t.Context(), time.Now().AddDate(0, 0, -30))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("应删除 1 条过期记录，实际 %d", n)
	}
	var left int64
	db.Model(&gbalarm.GBAlarm{}).Count(&left)
	if left != 1 {
		t.Fatalf("应剩 1 条记录，实际 %d", left)
	}
}

// 报警异步入库 worker：写库成功后才通知，且通知按策略合并
func TestAlarmPersistQueueProcess(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	var sent []string
	n := newAlarmNotifier(
		func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() },
		func(msg, deviceID, name string) { sent = append(sent, msg) },
	)
	q := newAlarmPersistQueue(core, db, n, 8)
	defer q.Close()
	ev := &gbs.AlarmEvent{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmTime: "2026-12-17T15:09:48", AlarmType: "2", AlarmTypeParam: "Motion", AlarmDescription: "Local Channel05 Motion"}
	if err := q.process(ev); err != nil {
		t.Fatalf("写库应成功: %v", err)
	}
	var count int64
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("应入库 1 条报警，实际 %d", count)
	}
	if len(sent) != 1 || !contains(sent[0], "运动目标检测") {
		t.Fatalf("应发出 1 条含类型的通知，实际 %v", sent)
	}
	// 同一窗口内第二条应被合并（不新增通知）
	if err := q.process(ev); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("窗口内第二条应合并，实际 %d 条通知", len(sent))
	}
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 2 {
		t.Fatalf("两条报警都应入库，实际 %d", count)
	}
}
