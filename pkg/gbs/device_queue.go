package gbs

import (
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
// 深度超限或超预算返回明确错误（调用方转 4xx 带 msg）。
func acquireDeviceOp(deviceID string) (func(), int, error) {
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
	select {
	case g.sem <- struct{}{}:
		return func() { <-g.sem }, pos, nil
	case <-timer.C:
		return nil, pos, ErrDeviceOpQueueTimeout
	}
}

// opProgress 在途检索操作的进度状态（排队/已发送/收页中/完成/失败），
// 供 progress 端点轮询与失败响应携带详情。
// 并发约定：进度只经 progressRegistry 的锁读写，对外一律返回快照副本，
// 调用方不得持有/修改共享指针（-race 验证）。
type opProgress struct {
	SN       string `json:"sn"`
	Op       string `json:"op"`    // recordinfo|playback|download
	State    string `json:"state"` // queued|sent|responding|done|failed
	QueuedAt int64  `json:"queued_at"`
	SentAt   int64  `json:"sent_at,omitempty"`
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
	for sn, e := range r.entries {
		if e.terminal && now.Sub(e.updatedAt) >= opProgressFinishedTTL {
			delete(r.entries, sn)
		}
	}
}

func progressInit(channelUID, deviceID string, p *opProgress) {
	r := opProgressStore
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.sweepLocked(now)
	e := &progressEntry{
		ownerChannel: channelUID,
		ownerDevice:  deviceID,
		p:            *p,
		updatedAt:    now,
		terminal:     isTerminalProgress(p.State),
	}
	r.entries[p.SN] = e
}

// progressUpdate 在锁内更新进度；channelUID 必须与登记时的发起通道一致
func progressUpdate(channelUID, sn string, fn func(*opProgress)) {
	r := opProgressStore
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[sn]
	if !ok || e.ownerChannel != channelUID {
		return
	}
	fn(&e.p)
	e.updatedAt = time.Now()
	e.terminal = isTerminalProgress(e.p.State)
}

// progressGet 返回进度快照；channelUID 与登记归属不一致时视为不存在（防越权查看他人进度）
func progressGet(channelUID, sn string) (opProgress, bool) {
	r := opProgressStore
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(time.Now())
	e, ok := r.entries[sn]
	if !ok || e.ownerChannel != channelUID {
		return opProgress{}, false
	}
	return e.p, true
}

// GetOpProgress 导出进度查询（web 层 progress 端点轮询用），调用方按通道归属校验
func GetOpProgress(channelUID, sn string) (*opProgress, bool) {
	p, ok := progressGet(channelUID, sn)
	if !ok {
		return nil, false
	}
	return &p, true
}

// progressSummary 失败响应携带的进度摘要文本
func progressSummary(channelUID, sn string) string {
	p, ok := progressGet(channelUID, sn)
	if !ok {
		return ""
	}
	return p.Op + " sn=" + p.SN + " state=" + p.State +
		" pages=" + strconv.Itoa(p.Pages) + "/" + strconv.Itoa(p.SumNum) +
		" items=" + strconv.Itoa(p.Items)
}
