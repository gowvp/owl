package api

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/gowvp/owl/pkg/gbs"
	"gorm.io/gorm"
)

// alarmQueueSize 报警异步入库队列容量。报警密集时（运动检测每 5 秒一条）
// 写入不阻塞 SIP 应答；队列满时回送 ERROR 让设备重发，避免静默丢失。
const alarmQueueSize = 1024

// alarmPolicyStore 从 metadatas 表读取报警通知策略（短 TTL 缓存，避免每次报警查库）。
type alarmPolicyStore struct {
	db       *gorm.DB
	mu       sync.Mutex
	policy   gbalarm.NotifyPolicy
	loadedAt time.Time
	ttl      time.Duration
}

func newAlarmPolicyStore(db *gorm.DB, ttl time.Duration) *alarmPolicyStore {
	s := &alarmPolicyStore{db: db, policy: gbalarm.DefaultNotifyPolicy(), ttl: ttl}
	s.reloadLocked()
	return s
}

func (s *alarmPolicyStore) reloadLocked() {
	row := struct {
		Ext string `gorm:"column:ext"`
	}{}
	err := s.db.Table("metadatas").Select("ext").Where("id = ?", gbalarm.NotifyPolicyID).Take(&row).Error
	if err != nil {
		// 未配置或表缺失：保持默认策略
		s.policy = gbalarm.DefaultNotifyPolicy()
	} else {
		s.policy = gbalarm.ParseNotifyPolicy(row.Ext)
	}
	s.loadedAt = time.Now()
}

// Get 返回当前策略（TTL 过期后重新读取，前端保存设置后最多一个 TTL 延迟生效）
func (s *alarmPolicyStore) Get() gbalarm.NotifyPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ttl <= 0 || time.Since(s.loadedAt) >= s.ttl {
		s.reloadLocked()
	}
	return s.policy
}

// alarmNotifier 把设备高频报警合并为窗口内最多一条 WebSocket 通知。
// 不同 key（设备 + 报警方式 + 报警类型）互不影响；合并的后续次数在下一窗口提示中带出。
type alarmNotifier struct {
	mu     sync.Mutex
	policy func() gbalarm.NotifyPolicy
	send   func(msg, deviceID, name string)
	now    func() time.Time
	states map[string]*alarmDedupeState
}

type alarmDedupeState struct {
	lastSent time.Time
	count    int // 上次发送后被合并（静默）的条数
}

func newAlarmNotifier(policy func() gbalarm.NotifyPolicy, send func(msg, deviceID, name string)) *alarmNotifier {
	return &alarmNotifier{
		policy: policy,
		send:   send,
		now:    time.Now,
		states: make(map[string]*alarmDedupeState),
	}
}

// Handle 接收一条已入库的报警，按策略决定是否发出 WebSocket 通知。
func (n *alarmNotifier) Handle(alarm *gbalarm.GBAlarm, deviceName string) {
	if alarm == nil {
		return
	}
	p := n.policy()
	now := n.now()
	if !p.ShouldNotify(alarm.AlarmPriority, alarm.AlarmMethod, alarm.AlarmType, now) {
		return
	}

	window := time.Duration(p.DedupeSeconds) * time.Second
	key := alarm.DeviceID + "|" + alarm.AlarmMethod + "|" + alarm.AlarmType
	suppressed := 0
	if window > 0 {
		n.mu.Lock()
		st := n.states[key]
		if st != nil && now.Sub(st.lastSent) < window {
			st.count++
			n.mu.Unlock()
			return
		}
		if st != nil {
			suppressed = st.count
		}
		n.states[key] = &alarmDedupeState{lastSent: now}
		n.pruneLocked(now)
		n.mu.Unlock()
	}
	n.emit(alarm, deviceName, suppressed)
}

// pruneLocked 清理超过 1 小时未活动的去重状态，避免长期运行的 map 无限增长
func (n *alarmNotifier) pruneLocked(now time.Time) {
	if len(n.states) < 256 {
		return
	}
	for k, st := range n.states {
		if now.Sub(st.lastSent) > time.Hour {
			delete(n.states, k)
		}
	}
}

func (n *alarmNotifier) emit(alarm *gbalarm.GBAlarm, deviceName string, suppressed int) {
	level := alarmPriorityNames[alarm.AlarmPriority]
	if level == "" {
		level = alarm.AlarmPriority
	}
	kind := alarmDisplayName(alarm.AlarmMethod, alarm.AlarmType, alarm.AlarmTypeParam, alarm.AlarmDescription)
	msg := fmt.Sprintf("报警事件：设备 %s 级别 %s 方式 %s 时间 %s",
		alarm.DeviceID, level, kind, alarm.AlarmTime)
	if suppressed > 0 {
		msg += fmt.Sprintf("（此前 %d 条同类报警已合并）", suppressed)
	}
	n.send(msg, alarm.DeviceID, deviceName)
}

// alarmPersistQueue 报警异步入库队列：SIP 回调只负责入队，写库与通知在后台串行执行，
// 避免数据库抖动/磁盘慢拖慢设备 MESSAGE 的应答时延。
type alarmPersistQueue struct {
	ch       chan *gbs.AlarmEvent
	core     gbalarm.Core
	db       *gorm.DB
	notifier *alarmNotifier
	dropped  atomic.Int64
}

func (q *alarmPersistQueue) start() {
	go func() {
		for ev := range q.ch {
			q.process(ev)
		}
	}()
}

func (q *alarmPersistQueue) enqueue(ev *gbs.AlarmEvent) bool {
	select {
	case q.ch <- ev:
		return true
	default:
		if n := q.dropped.Add(1); n <= 3 || n%100 == 0 {
			slog.Warn("报警入库队列已满，丢弃事件", "device_id", ev.DeviceID, "dropped_total", n)
		}
		return false
	}
}

func (q *alarmPersistQueue) process(ev *gbs.AlarmEvent) {
	var dev struct {
		ID   string `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	if err := q.db.Table("devices").Select("id, name").Where("device_id = ?", ev.DeviceID).Take(&dev).Error; err != nil {
		// 非国标设备码或设备未录入：DID 留空不影响入库
		dev.ID = ""
		dev.Name = ""
	}
	alarm, err := q.core.CreateGBAlarm(context.Background(), &gbalarm.CreateGBAlarmInput{
		DID:              dev.ID,
		DeviceID:         ev.DeviceID,
		AlarmPriority:    ev.AlarmPriority,
		AlarmTime:        ev.AlarmTime,
		AlarmMethod:      ev.AlarmMethod,
		AlarmDescription: ev.AlarmDescription,
		Longitude:        ev.Longitude,
		Latitude:         ev.Latitude,
		AlarmType:        ev.AlarmType,
		AlarmTypeParam:   ev.AlarmTypeParam,
		SN:               ev.SN,
	})
	if err != nil {
		slog.Error("报警事件入库失败", "device_id", ev.DeviceID, "err", err)
		return
	}
	q.notifier.Handle(alarm, dev.Name)
}

// startAlarmCleanup 按通知策略的 RetainDays 清理过期报警记录，每小时检查一次
func startAlarmCleanup(core gbalarm.Core, policy *alarmPolicyStore) {
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			p := policy.Get()
			if p.RetainDays > 0 {
				before := time.Now().AddDate(0, 0, -p.RetainDays)
				if n, err := core.DeleteBefore(context.Background(), before); err != nil {
					slog.Warn("清理过期报警记录失败", "err", err)
				} else if n > 0 {
					slog.Info("已清理过期报警记录", "rows", n, "retain_days", p.RetainDays)
				}
			}
			<-ticker.C
		}
	}()
}

// newAlarmNotifierForTest 装配与生产一致的 notifier（测试注入固定策略/发送器/时钟）
func newAlarmNotifierForTest(policy func() gbalarm.NotifyPolicy, send func(msg, deviceID, name string), now func() time.Time) *alarmNotifier {
	n := newAlarmNotifier(policy, send)
	if now != nil {
		n.now = now
	}
	return n
}
