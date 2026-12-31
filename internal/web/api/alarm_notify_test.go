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

// 同类报警（同一设备+方式+类型+级别）在合并窗口内只通知一次，下个窗口带出合并条数
func TestAlarmNotifierDedupe(t *testing.T) {
	var sent []string
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	policy := gbalarm.DefaultNotifyPolicy()
	policy.DedupeSeconds = 10
	n := newAlarmNotifierForTest(
		func() gbalarm.NotifyPolicy { return policy },
		func(msg, deviceID, name string) { sent = append(sent, msg) },
		nil,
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
	policy.Site.Priorities = []string{"1"}
	policy.Webhook.Priorities = []string{"1"}
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	n := newAlarmNotifierForTest(
		func() gbalarm.NotifyPolicy { return policy },
		func(msg, deviceID, name string) { sent++ },
		func(msg string) {},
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
	if err := db.Create(&metadata.Metadata{ID: gbalarm.NotifyPolicyID, Ext: `{"enabled":false,"priorities":["1"],"dedupe_seconds":30}`}).Error; err != nil {
		t.Fatal(err)
	}
	s := newAlarmPolicyStore(db, time.Minute)
	p := s.Get()
	if p.Enabled || len(p.Site.Priorities) != 1 || p.DedupeSeconds != 30 {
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
	if !p.Enabled || p.DedupeSeconds != 0 {
		t.Fatalf("未配置应回落默认策略（默认不合并），实际 %+v", p)
	}
}

// 队列满时 enqueue 返回错误（调用方回送 ERROR 让设备重发）
func TestAlarmPersistQueueFull(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	q := &alarmPersistQueue{
		ch:   make(chan alarmPersistItem, 1),
		core: core, db: db,
		notifier: newAlarmNotifier(func() gbalarm.NotifyPolicy { return gbalarm.DefaultNotifyPolicy() }, func(string, string, string) {}, nil),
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

// 报警异步入库 worker：写库确认后异步通知，通知按策略合并
func TestAlarmPersistQueueProcess(t *testing.T) {
	db := alarmTestDB(t)
	core := gbalarm.NewCore(gbalarmdb.NewDB(db))
	sent := make(chan string, 8)
	policy := gbalarm.DefaultNotifyPolicy()
	policy.DedupeSeconds = 10
	n := newAlarmNotifier(
		func() gbalarm.NotifyPolicy { return policy },
		func(msg, deviceID, name string) { sent <- msg },
		nil,
	)
	q := newAlarmPersistQueue(core, db, n, 8)
	defer q.Close()
	ev := &gbs.AlarmEvent{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmTime: "2026-12-17T15:09:48", AlarmType: "2", AlarmTypeParam: "Motion", AlarmDescription: "Local Channel05 Motion"}
	if err := q.enqueue(ev); err != nil {
		t.Fatalf("写库应成功: %v", err)
	}
	var count int64
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 1 {
		t.Fatalf("应入库 1 条报警，实际 %d", count)
	}
	select {
	case msg := <-sent:
		if !contains(msg, "运动目标检测") {
			t.Fatalf("通知应含类型，实际 %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("应异步发出通知")
	}
	// 同一窗口内第二条应被合并（不新增通知），但仍入库
	if err := q.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	db.Model(&gbalarm.GBAlarm{}).Count(&count)
	if count != 2 {
		t.Fatalf("两条报警都应入库，实际 %d", count)
	}
	select {
	case msg := <-sent:
		t.Fatalf("窗口内第二条应合并，实际又收到通知 %q", msg)
	case <-time.After(150 * time.Millisecond):
	}
}

// TestAlarmNotifierWebhookChannel 站内弹窗与 Webhook 各自按等级规则通知，且各自独立合并窗口：
// 站内静默某级别不影响 webhook 推送，反之亦然；通知文案带「设备名/通道名」与中文类型。
func TestAlarmNotifierWebhookChannel(t *testing.T) {
	var site, hook []string
	policy := gbalarm.DefaultNotifyPolicy()
	policy.Site.Priorities = []string{"1", "2"} // 站内只接 1~2 级
	policy.Webhook.Priorities = []string{"4"}   // webhook 只推 4 级
	policy.DedupeSeconds = 10
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	n := newAlarmNotifierForTest(
		func() gbalarm.NotifyPolicy { return policy },
		func(msg, deviceID, name string) { site = append(site, msg) },
		func(msg string) { hook = append(hook, msg) },
		func() time.Time { return now },
	)
	alarm := &gbalarm.GBAlarm{DeviceID: "34020000001320000005", AlarmPriority: "4", AlarmMethod: "5", AlarmType: "2"}
	n.Handle(alarm, "财务办公室/财务全场2")
	if len(site) != 0 {
		t.Fatalf("4 级不在站内允许级别，站内不应通知，实际 %v", site)
	}
	if len(hook) != 1 || !contains(hook[0], "运动目标检测") || !contains(hook[0], "财务办公室/财务全场2") {
		t.Fatalf("webhook 应收到 1 条含通道名与类型的通知，实际 %v", hook)
	}
	// 同一窗口内第二条：webhook 合并
	now = now.Add(2 * time.Second)
	n.Handle(alarm, "财务办公室/财务全场2")
	if len(hook) != 1 {
		t.Fatalf("webhook 窗口内应合并，实际 %d", len(hook))
	}
	// 1 级：站内通知、webhook 不通知（webhook 未允许 1 级）
	lvl1 := &gbalarm.GBAlarm{DeviceID: "34020000001320000005", AlarmPriority: "1", AlarmMethod: "5", AlarmType: "2"}
	n.Handle(lvl1, "财务办公室/财务全场2")
	if len(site) != 1 || len(hook) != 1 {
		t.Fatalf("1 级应只通知站内，实际 site=%d hook=%d", len(site), len(hook))
	}
}

// TestResolveAlarmSourceByChannel 报警源编码为 NVR 子通道编码时也能解析 DID 与「设备名/通道名」；
// 直连设备编码照常命中；未知编码返回空不阻断入库。
func TestResolveAlarmSourceByChannel(t *testing.T) {
	db := alarmTestDB(t)
	if err := db.Exec("CREATE TABLE devices (id TEXT PRIMARY KEY, device_id TEXT, name TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE channels (id TEXT PRIMARY KEY, channel_id TEXT, device_id TEXT, name TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO devices (id, device_id, name) VALUES ('gbdev1','32010200001180000001','财务办公室')").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO channels (id, channel_id, device_id, name) VALUES ('ch1','34020000001320000005','32010200001180000001','财务全场2')").Error; err != nil {
		t.Fatal(err)
	}
	did, name := resolveAlarmSource(db, "34020000001320000005")
	if did != "gbdev1" || name != "财务办公室/财务全场2" {
		t.Fatalf("通道编码应解析为设备/通道名，实际 did=%q name=%q", did, name)
	}
	did, name = resolveAlarmSource(db, "32010200001180000001")
	if did != "gbdev1" || name != "财务办公室" {
		t.Fatalf("设备编码应解析到设备，实际 did=%q name=%q", did, name)
	}
	if did, name := resolveAlarmSource(db, "99999999999999999999"); did != "" || name != "" {
		t.Fatalf("未知编码应返回空，实际 did=%q name=%q", did, name)
	}
}

// TestAlarmPolicyStoreCleanupCutoff 清理任务绕过 TTL 读取最新策略；读配置失败时跳过本轮清理
func TestAlarmPolicyStoreCleanupCutoff(t *testing.T) {
	db := alarmTestDB(t)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	s := newAlarmPolicyStore(db, time.Hour)
	// 无策略记录：默认关闭清理
	if _, ok := s.CleanupCutoff(now); ok {
		t.Fatal("默认策略不应执行清理")
	}
	// 写入按天数策略：即使 TTL 未过期也必须立即读到最新策略
	if err := db.Create(&metadata.Metadata{ID: gbalarm.NotifyPolicyID, Ext: `{"retention_mode":"days","retention_days":30}`}).Error; err != nil {
		t.Fatal(err)
	}
	if cutoff, ok := s.CleanupCutoff(now); !ok || !cutoff.Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("应绕过 TTL 读取最新清理策略: %v %v", cutoff, ok)
	}
	// 切换为按指定日期
	if err := db.Model(&metadata.Metadata{}).Where("id = ?", gbalarm.NotifyPolicyID).Update("ext", `{"retention_mode":"before","retention_before":"2026-12-01"}`).Error; err != nil {
		t.Fatal(err)
	}
	if cutoff, ok := s.CleanupCutoff(now); !ok || !cutoff.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("按日期截止时间错误: %v %v", cutoff, ok)
	}
	// 切换为关闭：立即停止清理
	if err := db.Model(&metadata.Metadata{}).Where("id = ?", gbalarm.NotifyPolicyID).Update("ext", `{"retention_mode":"off"}`).Error; err != nil {
		t.Fatal(err)
	}
	if _, ok := s.CleanupCutoff(now); ok {
		t.Fatal("关闭清理后不得再执行")
	}
	// 读取配置失败（metadatas 表缺失）：跳过清理，不得回落默认/旧策略
	if err := db.Migrator().DropTable(new(metadata.Metadata)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.CleanupCutoff(now); ok {
		t.Fatal("读取策略失败时不得执行清理")
	}
}

// 不同报警级别不得被同一去重窗口误合并：四级之后紧接一级都应通知
func TestAlarmNotifierDedupeByLevel(t *testing.T) {
	var sent []string
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.Local)
	policy := gbalarm.DefaultNotifyPolicy()
	policy.DedupeSeconds = 10
	n := newAlarmNotifierForTest(
		func() gbalarm.NotifyPolicy { return policy },
		func(msg, deviceID, name string) { sent = append(sent, msg) },
		nil,
		func() time.Time { return now },
	)
	base := gbalarm.GBAlarm{DeviceID: "34020000001320000005", AlarmMethod: "5", AlarmType: "2"}
	lv4 := base
	lv4.AlarmPriority = "4"
	n.Handle(&lv4, "NVR")
	now = now.Add(time.Second)
	lv1 := base
	lv1.AlarmPriority = "1"
	n.Handle(&lv1, "NVR")
	if len(sent) != 2 {
		t.Fatalf("不同级别报警不得被去重合并，实际 %d 条: %v", len(sent), sent)
	}
	if !contains(sent[0], "四级警情") || !contains(sent[1], "一级警情") {
		t.Fatalf("通知级别文案错误: %v", sent)
	}
	// 同级别窗口内仍应合并
	now = now.Add(2 * time.Second)
	n.Handle(&lv1, "NVR")
	if len(sent) != 2 {
		t.Fatalf("同级别窗口内应合并，实际 %d", len(sent))
	}
}
