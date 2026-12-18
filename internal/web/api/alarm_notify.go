package api

import (
	"context"
	"errors"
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
	// readFailed 最近一次读取配置是否因数据库错误失败（区别于「未配置」）。
	// 清理任务遇到读取失败必须跳过本轮，绝不能拿默认策略去删数据。
	readFailed bool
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
	switch {
	case err == nil:
		s.policy = gbalarm.ParseNotifyPolicy(row.Ext)
		s.readFailed = false
	case errors.Is(err, gorm.ErrRecordNotFound):
		// 未配置策略：保持默认（默认不清理历史告警）
		s.policy = gbalarm.DefaultNotifyPolicy()
		s.readFailed = false
	default:
		// 读配置失败（库不可用/表缺失等）：记录失败，清理任务本轮跳过；
		// 通知侧保持上次策略（初始为默认：通知全部、不清理）。
		slog.Warn("读取报警通知策略失败，保留上一次策略且跳过清理", "err", err)
		s.readFailed = true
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

// CleanupPolicy 返回清理任务使用的策略；读取配置失败时 ok=false，调用方必须跳过本轮删除。
func (s *alarmPolicyStore) CleanupPolicy() (gbalarm.NotifyPolicy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ttl <= 0 || time.Since(s.loadedAt) >= s.ttl {
		s.reloadLocked()
	}
	if s.readFailed {
		return gbalarm.NotifyPolicy{}, false
	}
	return s.policy, true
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

// alarmPersistAckBudget 单条报警等待「写库确认」的最长等待时间。
// 超过该时间调用方按失败处理（设备会收到 Result=ERROR 并重发），后台仍可能继续写完，
// 因此重试可能产生重复记录；设备重发本身就带同一 SN，属于可接受的最终一致语义。
const alarmPersistAckBudget = 10 * time.Second

// alarmPersistItem 队列项：ack 用于把后台写库结果回传给等待的 SIP 回调，
// 让「分发函数返回 nil」如实代表「告警已写入数据库」而不是「已放进内存队列」。
type alarmPersistItem struct {
	ev  *gbs.AlarmEvent
	ack chan error
}

// alarmPersistQueue 报警异步入库队列：按顺序写库（保持设备上报顺序），
// 但入队方会等待本条写库的确认结果——成功确认语义 = 数据库已提交。
// 关闭时由 Close 排空队列，已入队（且未超时）的事件不会因进程退出而丢。
type alarmPersistQueue struct {
	ch       chan alarmPersistItem
	core     gbalarm.Core
	db       *gorm.DB
	notifier *alarmNotifier
	dropped  atomic.Int64

	mu     sync.RWMutex
	closed bool
	// done 在 worker 排空并退出后关闭，Close 用以等待
	done chan struct{}
	// started 标记 worker 是否已启动（未启动的队列由 Close 直接丢弃，仅测试用）
	started bool
}

func newAlarmPersistQueue(core gbalarm.Core, db *gorm.DB, notifier *alarmNotifier, size int) *alarmPersistQueue {
	q := &alarmPersistQueue{
		ch:       make(chan alarmPersistItem, size),
		core:     core,
		db:       db,
		notifier: notifier,
		done:     make(chan struct{}),
	}
	q.start()
	return q
}

func (q *alarmPersistQueue) start() {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return
	}
	q.started = true
	q.mu.Unlock()
	go func() {
		defer close(q.done)
		for it := range q.ch {
			err := q.process(it.ev)
			if it.ack != nil {
				it.ack <- err
			}
		}
	}()
}

// enqueue 把事件交给写库 worker 并等待写库结果。
// 返回 nil 当且仅当事件已成功写入数据库（随后才发通知）；否则返回错误，
// SIP 层据此回送 Result=ERROR，设备按 GB28181 重发，避免静默丢告警。
func (q *alarmPersistQueue) enqueue(ev *gbs.AlarmEvent) error {
	it := alarmPersistItem{ev: ev, ack: make(chan error, 1)}
	q.mu.RLock()
	if q.closed {
		q.mu.RUnlock()
		return errors.New("报警入库队列已关闭")
	}
	select {
	case q.ch <- it:
		q.mu.RUnlock()
	default:
		q.mu.RUnlock()
		if n := q.dropped.Add(1); n <= 3 || n%100 == 0 {
			slog.Warn("报警入库队列已满，丢弃事件", "device_id", ev.DeviceID, "dropped_total", n)
		}
		return errors.New("报警入库队列已满")
	}
	select {
	case err := <-it.ack:
		return err
	case <-time.After(alarmPersistAckBudget):
		slog.Error("等待报警写库确认超时", "device_id", ev.DeviceID, "sn", ev.SN)
		return errors.New("报警入库确认超时")
	case <-q.done:
		return errors.New("报警入库队列已关闭")
	}
}

// Close 停止接收新事件并排空已入队事件（等待写库完成），供进程退出时调用。
func (q *alarmPersistQueue) Close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	q.mu.Unlock()
	close(q.ch)
	if q.started {
		<-q.done
	}
}

// process 写库并通知：返回 error 表示这条告警没有落库（调用方需让设备重试并记录错误）。
func (q *alarmPersistQueue) process(ev *gbs.AlarmEvent) error {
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
		slog.Error("报警事件入库失败，将回送设备 ERROR 让其重发", "device_id", ev.DeviceID, "sn", ev.SN, "err", err)
		return err
	}
	q.notifier.Handle(alarm, dev.Name)
	return nil
}

// 当前报警入库队列引用（供进程退出时排空）。用 atomic.Pointer 保存，
// 避免与测试/多次初始化竞态。
var alarmQueueForShutdown atomic.Pointer[alarmPersistQueue]

func setAlarmPersistQueueForShutdown(q *alarmPersistQueue) {
	alarmQueueForShutdown.Store(q)
}

// closeAlarmPersistQueueForShutdown 停机时排空报警入库队列：等待已入队事件的写库完成，
// 避免「入队成功但进程退出导致告警丢失」。
func closeAlarmPersistQueueForShutdown() {
	if q := alarmQueueForShutdown.Swap(nil); q != nil {
		q.Close()
	}
}

// 清理任务的检查间隔；测试可调小。
var alarmCleanupInterval = time.Hour

// runAlarmCleanupOnce 执行一轮清理：
//   - 默认关闭（retention_enabled=false）：不删任何历史告警，老实例升级不会丢历史数据；
//   - 读取配置失败（数据库错误等）：跳过本轮，绝不拿默认策略删数据；
//   - 只有管理员显式启用且天数 >0 才按天数删除。
func runAlarmCleanupOnce(core gbalarm.Core, policy *alarmPolicyStore) (deleted int64, didRun bool) {
	p, ok := policy.CleanupPolicy()
	if !ok {
		slog.Warn("报警保留清理跳过本轮：读取保留策略失败")
		return 0, false
	}
	days, enabled := p.ShouldCleanup()
	if !enabled {
		return 0, false
	}
	before := time.Now().AddDate(0, 0, -days)
	n, err := core.DeleteBefore(context.Background(), before)
	if err != nil {
		slog.Warn("清理过期报警记录失败", "err", err)
		return 0, false
	}
	if n > 0 {
		slog.Info("已清理过期报警记录", "rows", n, "retain_days", days)
	}
	return n, true
}

// startAlarmCleanup 每小时检查一次是否执行保留清理（首次在启动后一个周期才执行，
// 默认关闭时是纯空转，零删除）
func startAlarmCleanup(core gbalarm.Core, policy *alarmPolicyStore) {
	go func() {
		ticker := time.NewTicker(alarmCleanupInterval)
		defer ticker.Stop()
		for range ticker.C {
			runAlarmCleanupOnce(core, policy)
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
