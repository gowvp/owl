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
}

func newAlarmPolicyStore(db *gorm.DB, ttl time.Duration) *alarmPolicyStore {
	s := &alarmPolicyStore{db: db, policy: gbalarm.DefaultNotifyPolicy(), ttl: ttl}
	s.reloadLocked()
	return s
}

// reloadLocked 从 metadatas 读取策略；返回 true 表示读取成功或确认未配置（可安全使用策略），
// 返回 false 表示读取失败（调用方不得据此执行任何删除）。
func (s *alarmPolicyStore) reloadLocked() bool {
	row := struct {
		Ext string `gorm:"column:ext"`
	}{}
	err := s.db.Table("metadatas").Select("ext").Where("id = ?", gbalarm.NotifyPolicyID).Take(&row).Error
	switch {
	case err == nil:
		s.policy = gbalarm.ParseNotifyPolicy(row.Ext)
	case errors.Is(err, gorm.ErrRecordNotFound):
		// 未配置策略：回落默认（通知全部级别、历史清理默认关闭）
		s.policy = gbalarm.DefaultNotifyPolicy()
	default:
		// 读配置失败（库不可用/表缺失等）：通知侧保持上一次策略（初始为默认）
		slog.Warn("读取报警通知策略失败，保留上一次策略", "err", err)
		s.loadedAt = time.Now()
		return false
	}
	s.loadedAt = time.Now()
	return true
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

// CleanupCutoff 供每小时清理任务使用：绕过 TTL 直接读取最新策略，
// 避免刚切换为「不自动清理」仍被旧缓存触发删除；
// 读取配置失败时返回 false 跳过本轮，绝不拿默认或旧策略去删数据。
func (s *alarmPolicyStore) CleanupCutoff(now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.reloadLocked() {
		return time.Time{}, false
	}
	return s.policy.RetentionCutoff(now)
}

// alarmNotifier 把设备高频报警按通道分别合并为窗口内最多一条通知。
// 站内弹窗（WebSocket）与 Webhook（设备推送机器人）各自遵守自己的级别规则与合并窗口，
// 不同 key（设备 + 报警方式 + 报警类型）互不影响；合并的后续次数在下一次提示中带出。
type alarmNotifier struct {
	mu          sync.Mutex
	policy      func() gbalarm.NotifyPolicy
	siteSend    func(msg, deviceID, name string)
	webhookSend func(msg string)
	now         func() time.Time
	states      map[string]*alarmDedupeState
}

type alarmDedupeState struct {
	lastSent time.Time
	count    int // 上次发送后被合并（静默）的条数
}

func newAlarmNotifier(policy func() gbalarm.NotifyPolicy, siteSend func(msg, deviceID, name string), webhookSend func(msg string)) *alarmNotifier {
	return &alarmNotifier{
		policy:      policy,
		siteSend:    siteSend,
		webhookSend: webhookSend,
		now:         time.Now,
		states:      make(map[string]*alarmDedupeState),
	}
}

// Handle 接收一条已入库的报警，按策略分别决定站内弹窗与 webhook 是否发出通知。
func (n *alarmNotifier) Handle(alarm *gbalarm.GBAlarm, deviceName string) {
	if alarm == nil {
		return
	}
	p := n.policy()
	now := n.now()
	siteOK := p.ShouldNotifySite(alarm.AlarmPriority, alarm.AlarmMethod, alarm.AlarmType, now)
	webhookOK := p.ShouldNotifyWebhook(alarm.AlarmPriority, alarm.AlarmMethod, alarm.AlarmType, now)
	if !siteOK && !webhookOK {
		return
	}
	window := time.Duration(p.DedupeSeconds) * time.Second
	// 合并键包含报警级别：不同级别（尤其更高级别）不能因同设备/方式/类型被误合并
	key := alarm.DeviceID + "|" + alarm.AlarmMethod + "|" + alarm.AlarmType + "|" + gbalarm.PriorityBucket(alarm.AlarmPriority)
	if siteOK && n.siteSend != nil {
		if due, suppressed := n.allow("site", key, now, window); due {
			n.siteSend(buildAlarmNotifyMessage(alarm, deviceName, suppressed), alarm.DeviceID, deviceName)
		}
	}
	if webhookOK && n.webhookSend != nil {
		if due, suppressed := n.allow("webhook", key, now, window); due {
			n.webhookSend(buildAlarmNotifyMessage(alarm, deviceName, suppressed))
		}
	}
}

// allow 判断当前通道是否已过合并窗口；未过窗口则累加合并条数并返回 false。
func (n *alarmNotifier) allow(channel, key string, now time.Time, window time.Duration) (bool, int) {
	if window <= 0 {
		return true, 0
	}
	fullKey := channel + "|" + key
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.states[fullKey]
	if st != nil && now.Sub(st.lastSent) < window {
		st.count++
		return false, 0
	}
	suppressed := 0
	if st != nil {
		suppressed = st.count
	}
	n.states[fullKey] = &alarmDedupeState{lastSent: now}
	n.pruneLocked(now)
	return true, suppressed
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

// buildAlarmNotifyMessage 组装通知文案：优先显示可读名称（设备/通道名），
// 级别/方式/类型均按 GB/T 28181-2022 A.2.5.3 生成中文名，未知编码回退原始值。
func buildAlarmNotifyMessage(alarm *gbalarm.GBAlarm, deviceName string, suppressed int) string {
	level := "未分级"
	if bucket := gbalarm.PriorityBucket(alarm.AlarmPriority); bucket != gbalarm.PriorityUnknown {
		if name := alarmPriorityNames[bucket]; name != "" {
			level = name
		}
	}
	kind := alarmDisplayName(alarm.AlarmMethod, alarm.AlarmType, alarm.AlarmTypeParam, alarm.AlarmDescription)
	name := deviceName
	if name == "" {
		name = alarm.DeviceID
	}
	msg := fmt.Sprintf("报警事件：%s 级别 %s 方式 %s 时间 %s", name, level, kind, alarm.AlarmTime)
	if suppressed > 0 {
		msg += fmt.Sprintf("（此前 %d 条同类报警已合并）", suppressed)
	}
	return msg
}

// alarmPersistAckBudget 单条报警等待「写库确认」的最长等待时间。
// 超过该时间调用方按失败处理（设备会收到 Result=ERROR 并重发），后台仍可能继续写完，
// 因此重试可能产生重复记录；设备重发本身就带同一 SN，属于可接受的最终一致语义。
const alarmPersistAckBudget = 10 * time.Second

// alarmNotifyQueueSize 异步通知队列容量；满时丢弃本次通知（告警已落库并已应答设备），
// 不允许通知慢/阻塞反过来拖住入库或让设备误判失败重发。
const alarmNotifyQueueSize = 256

// alarmPersistItem 队列项：ack 用于把后台写库结果回传给等待的 SIP 回调，
// 让「分发函数返回 nil」如实代表「告警已写入数据库」而不是「已放进内存队列」。
type alarmPersistItem struct {
	ev  *gbs.AlarmEvent
	ack chan error
}

// alarmPersistQueue 报警异步入库队列：按顺序写库（保持设备上报顺序），
// 但入队方会等待本条写库的确认结果——成功确认语义 = 数据库已提交。
// 关闭时由 Close 排空队列，已入队（且未超时）的事件不会因进程退出而丢。
// alarmNotifyItem 已落库、等待发送通知的报警。
type alarmNotifyItem struct {
	alarm       *gbalarm.GBAlarm
	displayName string
}

type alarmPersistQueue struct {
	ch       chan alarmPersistItem
	notifyCh chan alarmNotifyItem
	core     gbalarm.Core
	db       *gorm.DB
	notifier *alarmNotifier
	dropped  atomic.Int64
	// notifyDropped 通知队列满导致的通知丢弃计数
	notifyDropped atomic.Int64

	mu     sync.RWMutex
	closed bool
	// done 在写库 worker 排空队列并退出后关闭，Close 用以等待
	done chan struct{}
	// notifyDone 在通知 worker 退出后关闭
	notifyDone chan struct{}
	// started 标记 worker 是否已启动（未启动的队列由 Close 直接丢弃，仅测试用）
	started bool
}

func newAlarmPersistQueue(core gbalarm.Core, db *gorm.DB, notifier *alarmNotifier, size int) *alarmPersistQueue {
	q := &alarmPersistQueue{
		ch:         make(chan alarmPersistItem, size),
		notifyCh:   make(chan alarmNotifyItem, alarmNotifyQueueSize),
		core:       core,
		db:         db,
		notifier:   notifier,
		done:       make(chan struct{}),
		notifyDone: make(chan struct{}),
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
	go q.runNotifier()
	go q.runPersister()
}

// runNotifier 独立消费通知，发送慢或阻塞不会影响写库与设备 ACK。
func (q *alarmPersistQueue) runNotifier() {
	defer close(q.notifyDone)
	for nt := range q.notifyCh {
		q.notifier.Handle(nt.alarm, nt.displayName)
	}
}

// runPersister 顺序写库；写库成功后立刻把结果 ACK 给等待的设备（不等通知），
// 再把通知非阻塞投递给通知 worker，避免设备误判入库失败而重发同一报警。
func (q *alarmPersistQueue) runPersister() {
	defer close(q.done)
	for it := range q.ch {
		alarm, displayName, err := q.persist(it.ev)
		if it.ack != nil {
			it.ack <- err
		}
		if err == nil {
			q.enqueueNotify(alarm, displayName)
		}
	}
	close(q.notifyCh)
}

// enqueueNotify 非阻塞投递通知；队列满时丢弃通知并记录，告警已落库并已应答设备。
func (q *alarmPersistQueue) enqueueNotify(alarm *gbalarm.GBAlarm, displayName string) {
	if q.notifyCh == nil || alarm == nil {
		return
	}
	select {
	case q.notifyCh <- alarmNotifyItem{alarm: alarm, displayName: displayName}:
	default:
		if n := q.notifyDropped.Add(1); n <= 3 || n%100 == 0 {
			slog.Warn("报警通知队列已满，丢弃本次通知", "device_id", alarm.DeviceID, "dropped_total", n)
		}
	}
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
// 入库必须先全部完成；通知 best-effort 排空：通知发送若长时间阻塞不让停机无限等待。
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
		select {
		case <-q.notifyDone:
		case <-time.After(time.Second):
			slog.Warn("等待报警通知排空超时，停机继续")
		}
	}
}

// persist 只负责写库并返回落库实体与显示名；返回 error 表示这条告警没有落库
// （调用方需让设备重试并记录错误）。通知由独立 worker 另行发送，不阻塞写库与 ACK。
func (q *alarmPersistQueue) persist(ev *gbs.AlarmEvent) (*gbalarm.GBAlarm, string, error) {
	// 报警源编码既可能是直连设备编码，也可能是 NVR 子通道编码：两种都能解析出平台设备与可读名称
	did, displayName := resolveAlarmSource(q.db, ev.DeviceID)
	alarm, err := q.core.CreateGBAlarm(context.Background(), &gbalarm.CreateGBAlarmInput{
		DID:              did,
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
		return nil, "", err
	}
	return alarm, displayName, nil
}

// resolveAlarmSource 从报警源国标编码解析平台设备 ID 与可读名称。
// 报警 DeviceID 可能是直连设备编码，也可能是 NVR 子通道编码（如 34020000001320000005）：
// 先按通道编码查归属设备，再按设备编码兜底，尽量补齐 DID 与「设备名/通道名」。
func resolveAlarmSource(db *gorm.DB, code string) (did, displayName string) {
	var dev struct {
		ID   string `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	var ch struct {
		DeviceID string `gorm:"column:device_id"`
		Name     string `gorm:"column:name"`
	}
	if err := db.Table("channels").Select("device_id, name").Where("channel_id = ?", code).Take(&ch).Error; err == nil {
		if err := db.Table("devices").Select("id, name").Where("device_id = ?", ch.DeviceID).Take(&dev).Error; err == nil {
			return dev.ID, joinAlarmName(dev.Name, ch.Name)
		}
		if ch.Name != "" {
			return "", ch.Name
		}
	}
	if err := db.Table("devices").Select("id, name").Where("device_id = ?", code).Take(&dev).Error; err == nil {
		return dev.ID, dev.Name
	}
	return "", ""
}

// joinAlarmName 组合「设备名/通道名」：任一为空时取另一个，都为空返回空串。
func joinAlarmName(deviceName, channelName string) string {
	switch {
	case deviceName != "" && channelName != "":
		return deviceName + "/" + channelName
	case channelName != "":
		return channelName
	default:
		return deviceName
	}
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

// newAlarmNotifierForTest 装配与生产一致的 notifier（测试注入固定策略/发送器/时钟）
func newAlarmNotifierForTest(policy func() gbalarm.NotifyPolicy, siteSend func(msg, deviceID, name string), webhookSend func(msg string), now func() time.Time) *alarmNotifier {
	n := newAlarmNotifier(policy, siteSend, webhookSend)
	if now != nil {
		n.now = now
	}
	return n
}
