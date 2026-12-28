package gbs

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/ixugo/goddd/pkg/reason"
)

// 设备检索操作串行化：部分 NVR 的 RecordInfo/回放 INVITE 信令串行单应答，
// 并发查询会互相丢响应导致超时 400；按设备排队串行执行，超预算明确限流。
const (
	deviceOpQueueDepth = 8                // 每设备排队深度上限
	deviceOpWaitBudget = 15 * time.Second // 排队等待预算
)

var (
	// ErrDeviceOpQueueFull 排队深度超限，快速失败防探针风暴堆雪崩
	ErrDeviceOpQueueFull = reason.ErrUsedLogic.WithMsg("设备录像操作排队已满，请稍后重试")
	// ErrDeviceOpQueueTimeout 排队超预算，设备串行处理中
	ErrDeviceOpQueueTimeout = reason.ErrUsedLogic.WithMsg("设备录像操作排队超时：设备串行处理中，请重试或降低并发")
)

// errRecordQueryTimeoutRich 超时错误携带进度摘要
func errRecordQueryTimeoutRich(summary string) error {
	return reason.ErrUsedLogic.WithMsg("录像目录查询超时：" + summary)
}

// contextError 把请求上下文的中断转成带 msg 的 reason 错误：
// 客户端主动取消不是设备查询失败（前端不应展示成设备错误）。
func contextError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return reason.ErrUsedLogic.WithMsg("录像目录查询超时（整体时限已到）")
	case errors.Is(err, context.Canceled):
		return reason.ErrUsedLogic.WithMsg("录像目录查询已取消")
	default:
		return reason.ErrUsedLogic.WithMsg("录像目录查询中断：" + err.Error())
	}
}

type deviceOpGate struct {
	sem     chan struct{} // 容量 1：同设备同时仅一条检索操作在途
	waiters int
	mu      sync.Mutex
}

var deviceGates = &sync.Map{} // deviceID -> *deviceOpGate

func gateFor(deviceID string) *deviceOpGate {
	v, _ := deviceGates.LoadOrStore(deviceID, &deviceOpGate{sem: make(chan struct{}, 1)})
	return v.(*deviceOpGate)
}

// acquireDeviceOp 排队获取设备检索操作许可；返回 release 与入队位次。
// 深度超限、排队超预算或请求上下文结束（客户端取消/总时限到）返回明确错误。
// 排队等待也消耗调用方传入的总预算：同时监听 ctx.Done()，取消即退出队列。
func acquireDeviceOp(ctx context.Context, deviceID string) (func(), int, error) {
	g := gateFor(deviceID)
	g.mu.Lock()
	if g.waiters >= deviceOpQueueDepth {
		g.mu.Unlock()
		return nil, 0, ErrDeviceOpQueueFull
	}
	pos := g.waiters
	g.waiters++
	g.mu.Unlock()

	timer := time.NewTimer(deviceOpWaitBudget)
	defer func() {
		timer.Stop()
		g.mu.Lock()
		g.waiters--
		g.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return nil, pos, contextError(err)
	}
	select {
	case g.sem <- struct{}{}:
		// 取到许可后再检查一次：排队期间请求已被取消/超时则立即释放许可，不发送任何 SIP 请求
		if err := ctx.Err(); err != nil {
			<-g.sem
			return nil, pos, contextError(err)
		}
		return func() { <-g.sem }, pos, nil
	case <-ctx.Done():
		return nil, pos, contextError(ctx.Err())
	case <-timer.C:
		return nil, pos, ErrDeviceOpQueueTimeout
	}
}

// opProgress 在途检索操作的进度状态（排队/收页中/完成/失败），
// 供 progress 端点轮询与失败响应携带详情。
// 并发约定：进度只经 progressRegistry 的锁读写，对外一律返回快照副本，
// 调用方不得持有/修改共享指针（-race 验证）。
//
// 操作身份 QueryID 由客户端在发起检索时生成并回传，与 SIP 协议层 SN 分开：
// SN 随 RecordInfo 命令下发、由设备回显、只用于匹配回复帧；进度只认 QueryID。
type opProgress struct {
	QueryID  string `json:"query_id"`
	Op       string `json:"op"`    // recordinfo|playback|download
	State    string `json:"state"` // queued|responding|done|failed
	QueuedAt int64  `json:"queued_at"`
	Pages    int    `json:"pages"`
	Items    int    `json:"items"`
	SumNum   int    `json:"sum_num"`
	LastMsg  string `json:"last_msg,omitempty"`
}

// opProgressFinishedTTL 已结束（done/failed）进度记录的保留时间，过期后清理，
// 避免长期运行后 progressRegistry 无限增长。
var opProgressFinishedTTL = 10 * time.Minute

type progressEntry struct {
	ownerChannel string // 发起查询的平台通道 UID（用于进度查询的归属校验）
	ownerDevice  string // 发起查询的国标设备编码
	p            opProgress
	updatedAt    time.Time
	terminal     bool
}

// progressKey 进度键：通道 + 操作身份（QueryID）。
// QueryID 由客户端生成、同通道内唯一，避免两次检索/两台设备的进度互相覆盖；
// 归属校验边界是发起通道，故以通道为命名空间。
func progressKey(channelUID, queryID string) string { return channelUID + "|" + queryID }

type progressRegistry struct {
	mu        sync.Mutex
	entries   map[string]*progressEntry
	lastSweep time.Time
}

var opProgressStore = &progressRegistry{entries: make(map[string]*progressEntry)}

func isTerminalProgress(state string) bool {
	return state == "done" || state == "failed"
}

// sweepLocked 清理过期的已结束进度记录（每分钟最多执行一次）
func (r *progressRegistry) sweepLocked(now time.Time) {
	if now.Sub(r.lastSweep) < time.Minute {
		return
	}
	r.lastSweep = now
	for key, e := range r.entries {
		if e.terminal && now.Sub(e.updatedAt) >= opProgressFinishedTTL {
			delete(r.entries, key)
		}
	}
}

// progressInit 登记一次检索操作的进度，返回是否登记成功。
// 同一通道下 QueryID 是操作身份：已有同名的在途操作时拒绝登记（避免两次检索
// 共用一份进度互相覆盖）；已结束的记录允许复用同名身份（重试场景）。
func progressInit(channelUID, deviceID string, p *opProgress) bool {
	r := opProgressStore
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	// 防御性兜底：测试/旧路径可能构造了未初始化 map 的注册表
	if r.entries == nil {
		r.entries = make(map[string]*progressEntry)
	}
	r.sweepLocked(now)
	key := progressKey(channelUID, p.QueryID)
	if e, exists := r.entries[key]; exists && !e.terminal {
		return false
	}
	r.entries[key] = &progressEntry{
		ownerChannel: channelUID,
		ownerDevice:  deviceID,
		p:            *p,
		updatedAt:    now,
		terminal:     isTerminalProgress(p.State),
	}
	return true
}

// progressUpdate 在锁内更新进度；channelUID 必须与登记时的发起通道一致。
// 终态（done/failed）不可回退：终态后的迟到帧/迟到更新一律忽略，
// 防止迟到响应把进度从终态改回中间态（评审意见 #81）。
func progressUpdate(channelUID, queryID string, fn func(*opProgress)) {
	r := opProgressStore
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[progressKey(channelUID, queryID)]
	if !ok || e.ownerChannel != channelUID || e.terminal {
		return
	}
	fn(&e.p)
	e.updatedAt = time.Now()
	e.terminal = isTerminalProgress(e.p.State)
}

// progressGet 返回进度快照；channelUID 与登记归属不一致时视为不存在（防越权查看他人进度）
func progressGet(channelUID, queryID string) (opProgress, bool) {
	r := opProgressStore
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(time.Now())
	e, ok := r.entries[progressKey(channelUID, queryID)]
	if !ok || e.ownerChannel != channelUID {
		return opProgress{}, false
	}
	return e.p, true
}

// GetOpProgress 导出进度查询（web 层 progress 端点轮询用），调用方按通道归属校验
func GetOpProgress(channelUID, queryID string) (*opProgress, bool) {
	p, ok := progressGet(channelUID, queryID)
	if !ok {
		return nil, false
	}
	return &p, true
}

// progressSummary 失败响应携带的进度摘要文本
func progressSummary(channelUID, queryID string) string {
	p, ok := progressGet(channelUID, queryID)
	if !ok {
		return ""
	}
	return p.Op + " query_id=" + p.QueryID + " state=" + p.State +
		" pages=" + strconv.Itoa(p.Pages) + "/" + strconv.Itoa(p.SumNum) +
		" items=" + strconv.Itoa(p.Items)
}
