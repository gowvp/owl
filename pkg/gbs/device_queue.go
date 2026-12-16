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

var opProgressStore = &sync.Map{} // sn -> *opProgress

func progressSet(p *opProgress) { opProgressStore.Store(p.SN, p) }

func progressGet(sn string) (*opProgress, bool) {
	v, ok := opProgressStore.Load(sn)
	if !ok {
		return nil, false
	}
	return v.(*opProgress), true
}

// GetOpProgress 导出进度查询（web 层 progress 端点轮询用）
func GetOpProgress(sn string) (*opProgress, bool) { return progressGet(sn) }

// progressSummary 失败响应携带的进度摘要文本
func progressSummary(sn string) string {
	p, ok := progressGet(sn)
	if !ok {
		return ""
	}
	return p.Op + " sn=" + p.SN + " state=" + p.State +
		" pages=" + strconv.Itoa(p.Pages) + "/" + strconv.Itoa(p.SumNum) +
		" items=" + strconv.Itoa(p.Items)
}
