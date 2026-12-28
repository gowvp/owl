package gbs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/ixugo/goddd/pkg/reason"
)

// MessageRecordInfoResponse 目录列表
type MessageRecordInfoResponse struct {
	CmdType  string       `xml:"CmdType"`
	SN       int          `xml:"SN"`
	DeviceID string       `xml:"DeviceID"`
	SumNum   int          `xml:"SumNum"`
	Item     []RecordItem `xml:"RecordList>Item"`
}

// RecordItem 目录详情
type RecordItem struct {
	// DeviceID 设备编号
	DeviceID string `xml:"DeviceID" bson:"DeviceID" json:"DeviceID"`
	// Name 设备名称
	Name      string `xml:"Name" bson:"Name" json:"Name"`
	FilePath  string `xml:"FilePath" bson:"FilePath" json:"FilePath"`
	Address   string `xml:"Address" bson:"Address" json:"Address"`
	StartTime string `xml:"StartTime" bson:"StartTime" json:"StartTime"`
	EndTime   string `xml:"EndTime" bson:"EndTime" json:"EndTime"`
	Secrecy   int    `xml:"Secrecy" bson:"Secrecy" json:"Secrecy"`
	Type      string `xml:"Type" bson:"Type" json:"Type"`
}

// recordList 单次分片查询的应答状态（每片一个，互不共享）
//
// 同步约定：分片的所有字段只在 l 保护下读写；跨分片的共享状态一律不放这里
// （历史问题：跨分片共用去重集合 + 各片各持一把锁 → 数据竞争）。
// 分片生命周期的唯一所有者是调用方：调用方 mergeSlice 时在锁内把 closed 置真，
// 此后迟到帧即使已匹配到在途查询，也只会看到 closed 并被丢弃。
type recordList struct {
	// deviceID 请求发往的注册设备国标编码（SIP From 身份，回复必须来自同一台设备）
	deviceID string
	// targetID 录像归属的国标编码（NVR 子通道一般是通道编码）
	targetID string
	// channelUID 发起查询的平台通道 UID，用于进度归属校验
	channelUID string
	sn         int // 本次分片查询 SN（随 RecordInfo 命令下发，设备须回显；仅用于匹配回复帧）
	// queryID 本次 API 级检索的操作身份（进度查询凭据；与 SIP 分片 SN 无关）
	queryID string
	// agg 所属的整次检索累加器：帧到达时向它上报实时进度（测试构造的分片可为 nil）
	agg *recordAggregate
	// lastSum 本分片设备声称的条目总数（取各帧最大值；只用于本片收齐判定）
	lastSum int
	// frames 本分片收到的匹配回复帧数（含 SumNum=0 空响应，用于区分「无录像」与「无响应」）
	frames int
	// done 本片收齐（含国标空目录）时关闭，供调用方结束等待；在 l 保护下关闭且只关一次
	done chan struct{}
	// closed 已由调用方收口（mergeSlice 取走快照），此后的帧不再写入
	closed bool
	num    int
	data   []recSeg
	l      *sync.Mutex
	s, e   int64
	// seen 本片内的重传去重集合（仅本片，不跨片共享）。GB28181 RecordInfo 走 UDP，
	// 同一响应帧可能被设备重传多次；按条目内容指纹去重，避免重复计数导致提前「收齐」。
	seen map[string]struct{}
}

// recordQueryTimeout 等待设备返回单个窗口分片完整录像目录的最长时间（var 便于测试注入）
var recordQueryTimeout = 15 * time.Second

// recordSliceWindow 单次向设备发起检索的最大窗口。
// GB/T 28181-2022 附录 M 建议设备逐帧「收到上一帧应答再发下一帧」串行回复，
// 回复帧数随窗口内条目数线性增长，慢设备在长窗口下无法在单帧超时内回完。
// 服务端把长窗口自动拆成连续的分片串行查询取并集，使每片可在单轮回复内收齐。
const recordSliceWindow = 72 * time.Hour

// RecordQueryTotalBudget 一次 API 级检索的总时钟预算（HTTP 层据此建立请求级 deadline，含通道查询等前置耗时）；
// 排队等待、SIP 发送、逐片等待响应与全部分片都消耗同一份剩余预算；
// 到期立即收口已有结果（有记录按 partial=true 返回），不再各环节独立计时叠加。
const RecordQueryTotalBudget = 45 * time.Second

// recordQuerySendTimeout 单个分片 SIP 发送的写入时限（设备连接写阻塞时不拖住整个请求）；
// 不给共享连接设置全局 deadline（会影响同连接其它设备/信令），改为独立 goroutine 按上限等待。
var recordQuerySendTimeout = 5 * time.Second

// MaxRecordQuerySpan 单次录像目录检索允许的最大时间跨度：超出直接 400，
// 避免单个请求拆出巨量分片（分片本身按需惰性计算，不再预分配全部区间）。
const MaxRecordQuerySpan = 90 * 24 * time.Hour

// sendRecordInfoRequest 发送一帧 RecordInfo 查询请求；var 便于测试注入（同 recordQueryTimeout）。
var sendRecordInfoRequest = func(srv *Server, dev *Device, targetID string, sn int, start, end int64, recType string) error {
	_, err := srv.wrapRequest(dev, sip.MethodMessage, &sip.ContentTypeXML, sip.GetRecordInfoXML(targetID, sn, start, end, recType))
	return err
}

// normalizeRecordType 将检索类型对齐 GB/T 28181-2022 A.2.4.5 的取值（time/alarm/manual/all）。
// event 为行业对报警录像的惯用叫法，兼容为别名映射到 alarm；
// 空值保持历史行为默认 time；未知取值回退 time 并记日志。
func normalizeRecordType(recType string) string {
	switch recType {
	case "":
		return "time"
	case "event":
		return "alarm"
	case "time", "alarm", "manual", "all":
		return recType
	default:
		slog.Warn("未知的录像检索类型，回退为 time", "type", recType)
		return "time"
	}
}

type recordRange struct{ s, e int64 }

// recordSliceCount 查询窗口需要拆成的分片数（分片区间按需惰性计算，避免为未执行的分片预分配内存）
func recordSliceCount(start, end int64) int {
	if end <= start {
		return 0
	}
	seg := int64(recordSliceWindow / time.Second)
	return int((end - start + seg - 1) / seg)
}

// recordSliceAt 返回第 i 片（0 起始）的时间区间：连续、相邻片首尾相接（共享边界秒）、
// 每片不超过 recordSliceWindow，末片止于查询窗口末尾。
func recordSliceAt(start, end int64, i int) recordRange {
	seg := int64(recordSliceWindow / time.Second)
	s := start + int64(i)*seg
	e := s + seg
	if e > end {
		e = end
	}
	return recordRange{s: s, e: e}
}

// recordInterruptNote 请求被取消/总预算到期时写入 partial 说明的文案
func recordInterruptNote(err error) string {
	if errors.Is(err, context.Canceled) {
		return "请求已取消，剩余分片未完成"
	}
	return "整体时间预算用尽，剩余分片未完成"
}

// recordQueries 进行中的录像目录查询集合（key 为 SN，值为同一 SN 的少量在途查询）。
// 关联规则（取代此前「SN-only 匹配」与「全平台仅一个在途查询」两条全局兜底）：
// 回复必须同时满足
//  1. 正在执行中：条目只在查询生命周期内存在，超时/完成即移除，迟到回复找不到条目被丢弃；
//  2. 来自发起该查询的设备：SIP From 身份等于注册设备编码或其目标通道编码；
//  3. SN 回显与查询一致；
//  4. 回复 XML 里的 DeviceID 为空、等于目标通道编码、或等于父设备编码（兼容把子通道回填为
//     父设备 ID 的固件——两者都指向同一台设备、同一次查询）。
//
// 不满足的一律丢弃：多台 NVR 并发查询时各自回复只落到自己的查询，不会串结果。
type recordQueries struct {
	mu      sync.Mutex
	entries map[int][]*recordList // sn -> 在途查询（同一 SN 碰撞时保留全部，按发送方区分）
}

var _recordQueries = &recordQueries{entries: make(map[int][]*recordList)}

func (q *recordQueries) register(info *recordList) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.entries[info.sn] = append(q.entries[info.sn], info)
}

func (q *recordQueries) remove(info *recordList) {
	q.mu.Lock()
	defer q.mu.Unlock()
	list := q.entries[info.sn]
	for i, e := range list {
		if e == info {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(q.entries, info.sn)
	} else {
		q.entries[info.sn] = list
	}
}

// match 按 SN + 发送方设备 + 回复 DeviceID 归属 查找在途查询；找不到返回 nil（丢弃该回复）。
// 同一 SN 下有多条在途查询时（随机碰撞或重放），先按「回复 DeviceID == 目标通道编码」精确匹配；
// 若回复 DeviceID 为空或只给了父设备编码而仍有多条候选，则无法确定归属，宁可不认领该回复。
func (q *recordQueries) match(sender string, msg *MessageRecordInfoResponse) *recordList {
	q.mu.Lock()
	defer q.mu.Unlock()
	var fallback *recordList
	fallbackCount := 0
	for _, info := range q.entries[msg.SN] {
		// 发送方必须是发起查询的设备本身或它的目标通道（同一台 NVR 的编码）
		if sender != info.deviceID && sender != info.targetID {
			continue
		}
		// 回复里的 DeviceID 只允许为空 / 目标通道 / 父设备编码
		if msg.DeviceID != "" && msg.DeviceID != info.targetID && msg.DeviceID != info.deviceID {
			continue
		}
		if msg.DeviceID != "" && msg.DeviceID == info.targetID {
			return info
		}
		fallback = info
		fallbackCount++
	}
	if fallbackCount == 1 {
		return fallback
	}
	return nil
}

// recSeg 单条录像条目的原始时段，保留设备上报的类型供合并与前端着色。
type recSeg struct {
	start int64
	end   int64
	typ   string
}

// recordAggregate 整次 API 级检索的结果累加器。
//
// 并发约定：结果字段（seen/data/received/sumNum/...）只由 QueryRecordInfo 这一个
// 调用方 goroutine 读写（分片串行发起、逐片 mergeSlice），不需要锁；
// mu 只保护「进度实时计数」——帧处理器 goroutine 会在收到响应时立即上报当前分片
// 的条目数，使单分片/单日检索期间也能看到真实的条目接收比例（评审 #85-2）。
type recordAggregate struct {
	// mu 只保护进度实时计数（锁顺序：分片锁 -> mu -> 进度注册表锁）
	mu              sync.Mutex
	channelUID      string // 进度归属通道
	queryID         string // 本次检索的操作身份
	committedItems  int    // 已完成分片累计的条目数（取结果去重后的口径）
	committedSumNum int    // 已完成分片累计的设备声称总数
	liveItems       int    // 当前在途分片已收到的条目数
	liveSumNum      int    // 当前在途分片设备声称的总数
	pages           int    // 已收到的匹配回复帧数

	seen     map[string]struct{} // 跨片结果去重（按裁剪到分片窗口后的时段指纹）
	frames   int                 // 全部分片累计收到的匹配回复帧数（含空响应）
	data     []recSeg            // 全部分片累积的时段（含类型）
	received int                 // 去重后实际并入结果的条目数
	sumNum   int                 // 各分片设备声称条目总数之和（未知分片记 0）
	slices   int                 // 计划分片数
	done     int                 // 完整收齐的分片数
	partial  bool                // 是否有分片未收齐/未发起
	note     string              // partial 原因（错误信息与 progress 用）
}

// newRecordAggregate 创建整次检索的结果累加器：channelUID/queryID 决定进度归属与操作身份
// （构造时统一绑定，避免忘记赋值导致进度更新静默失效）。
func newRecordAggregate(channelUID, queryID string, slices int) *recordAggregate {
	return &recordAggregate{
		channelUID: channelUID,
		queryID:    queryID,
		slices:     slices,
		seen:       make(map[string]struct{}),
	}
}

func (a *recordAggregate) hasData() bool { return len(a.data) > 0 }

// beginSlice 新分片开始：清空当前分片的实时计数（已完成分片的累计保留）
func (a *recordAggregate) beginSlice() {
	a.mu.Lock()
	a.liveItems, a.liveSumNum = 0, 0
	a.publishLocked("")
	a.mu.Unlock()
}

// reportFrame 收到响应帧即更新当前分片的实时计数（分片处理器调用）。
// 只影响进度，不改结果字段（结果在 mergeSlice 里由调用方 goroutine 统一收口）。
func (a *recordAggregate) reportFrame(items, sumNum int) {
	a.mu.Lock()
	a.liveItems, a.liveSumNum = items, sumNum
	a.pages++
	a.publishLocked("responding")
	a.mu.Unlock()
}

// publishLocked 把「已完成分片累计 + 当前分片实时」写入进度（调用前需持有 a.mu）
func (a *recordAggregate) publishLocked(state string) {
	progressUpdate(a.channelUID, a.queryID, func(p *opProgress) {
		p.Items = a.committedItems + a.liveItems
		p.SumNum = a.committedSumNum + a.liveSumNum
		p.Pages = a.pages
		if state != "" {
			p.State = state
		}
	})
}

// segKey 结果去重指纹：用裁剪到分片窗口后的时段 + 类型。
// 录像文件横跨分片边界时，两片各自裁剪到自己的窗口，裁剪后的时段不同不会被误去重，
// 两段随后由 transRecordList 按「首尾相接且类型相同」合并回完整一段。
func segKey(seg recSeg) string {
	return strconv.FormatInt(seg.start, 10) + "|" + strconv.FormatInt(seg.end, 10) + "|" + seg.typ
}

// mergeSlice 收口一个分片：在分片锁内取快照并置 closed（此后迟到帧一律丢弃），
// 再在调用方自己的单线程里把结果并入总集（跨片去重在此完成）。
func (a *recordAggregate) mergeSlice(info *recordList) {
	info.l.Lock()
	if info.closed {
		info.l.Unlock()
		return
	}
	info.closed = true
	data, lastSum, frames := info.data, info.lastSum, info.frames
	info.l.Unlock()

	for _, seg := range data {
		key := segKey(seg)
		if _, dup := a.seen[key]; dup {
			continue
		}
		a.seen[key] = struct{}{}
		a.data = append(a.data, seg)
		a.received++
	}
	a.sumNum += lastSum
	a.frames += frames

	// 该片并入结果：已完成分片的进度累计取结果去重后的口径，并清空当前分片实时计数
	a.mu.Lock()
	a.committedItems = a.received
	a.committedSumNum = a.sumNum
	a.liveItems, a.liveSumNum = 0, 0
	a.publishLocked("")
	a.mu.Unlock()
}

// build 汇总为最终结果：合并时段、按天分组，并携带部分结果标记。
func (a *recordAggregate) build() Records {
	records := transRecordList(a.data)
	if records.Data == nil {
		// 明确返回空数组而不是 null，调用方按「空清单」处理
		records.Data = []RecordDate{}
	}
	records.QueryID = a.queryID
	records.Received = a.received
	records.SumNum = a.sumNum
	records.Partial = a.partial
	return records
}

// QueryRecordInfo 向设备查询录像目录，同步等待聚合结果。
// channelUID: 发起查询的平台通道 UID（进度归属校验；为空时用通道/设备编码代替）
// deviceID: 注册设备的国标编码，用于定位 SIP 连接
// targetID: 录像归属的国标编码——NVR 子通道传通道编码，直连设备传设备编码
// recType: 检索类型，取值对齐 GB/T 28181-2022 A.2.4.5（time/alarm/manual/all，event 兼容映射 alarm），空值默认 time
// queryID: 客户端生成的本次检索唯一标识（进度查询凭据，与 SIP 分片 SN 分开）；空时服务端生成一个并在响应 query_id 回显
//
// 长窗口自动按 recordSliceWindow 拆片串行查询（设备侧同设备串行队列保证同一时刻只有一条检索在途）；
// 整体预算 recordQueryBudget。只要有任何条目到达就返回结果，未收齐时 partial=true 且携带
// received/sum_num 说明缺口；完全没有任何条目时保持旧的显式超时失败语义。
func (g *GB28181API) QueryRecordInfo(ctx context.Context, channelUID, deviceID, targetID string, start, end int64, recType, queryID string) (*Records, error) {
	if end <= start {
		return nil, ErrRecordRangeInvalid
	}
	if int64(end-start) > int64(MaxRecordQuerySpan/time.Second) {
		return nil, reason.ErrBadRequest.WithMsg("查询时间跨度超出上限（最多 90 天）")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		// 请求在入口已取消：不占用队列、不登记进度、不发任何 SIP
		return nil, contextError(err)
	}
	dev, ok := g.svr.memoryStorer.Load(deviceID)
	if !ok || !dev.IsOnline {
		return nil, ErrDeviceOffline
	}
	if channelUID == "" {
		channelUID = targetID
		if channelUID == "" {
			channelUID = deviceID
		}
	}
	recType = normalizeRecordType(recType)

	// 总预算从本函数进入即起算：排队等待、SIP 发送、逐片等待与全部分片共用同一剩余预算；
	// ctx 结束（客户端取消或总预算到期）立即收口已收到的结果。
	// 若上层（HTTP 层）已有更早的 deadline 则沿用其剩余预算，否则按默认总预算兜底
	ctx, cancel := context.WithTimeout(ctx, RecordQueryTotalBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()

	// 进度以操作身份 queryID 登记（客户端生成，同通道唯一），与 SIP 分片 SN 完全分开；
	// 未提供时服务端生成一个并在响应 query_id 回显。
	queryID = strings.TrimSpace(queryID)
	if queryID == "" {
		queryID = uuid.NewString()
	}
	if !progressInit(channelUID, deviceID, &opProgress{QueryID: queryID, Op: "recordinfo", State: "queued", QueuedAt: time.Now().Unix()}) {
		return nil, reason.ErrUsedLogic.WithMsg("该 query_id 的录像检索仍在进行中，请更换 query_id 后重试")
	}

	// 设备串行队列（防并发丢响应超时 400）：整次多分片检索占用一个队列位；
	// 排队等待同样消耗总预算，请求取消即退出队列且不发 SIP。
	release, _, qerr := acquireDeviceOp(ctx, deviceID)
	if qerr != nil {
		progressUpdate(channelUID, queryID, func(p *opProgress) {
			p.State = "failed"
			p.LastMsg = qerr.Error()
		})
		return nil, qerr
	}
	defer release()

	total := recordSliceCount(start, end)
	agg := newRecordAggregate(channelUID, queryID, total)
	for i := 0; i < total; i++ {
		if err := ctx.Err(); err != nil {
			agg.partial = true
			if agg.note == "" {
				agg.note = recordInterruptNote(err)
			}
			break
		}
		rem := time.Until(deadline)
		if rem <= 100*time.Millisecond {
			agg.partial = true
			if agg.note == "" {
				agg.note = fmt.Sprintf("整体时间预算用尽，剩余 %d 个分片未发起", total-i)
			}
			break
		}
		timeout := rem
		if timeout > recordQueryTimeout {
			timeout = recordQueryTimeout
		}
		seg := recordSliceAt(start, end, i)
		if err := g.queryRecordSlice(ctx, dev, agg, channelUID, queryID, deviceID, targetID, seg, recType, timeout); err != nil {
			// 发送级失败：已有条目则降级为部分结果，否则维持旧的显式失败语义
			agg.partial = true
			if agg.note == "" {
				if cerr := ctx.Err(); cerr != nil {
					agg.note = recordInterruptNote(cerr)
				} else {
					agg.note = fmt.Sprintf("分片[%d/%d]发送失败: %v", i+1, total, err)
				}
			}
			if !agg.hasData() {
				summary := progressSummary(channelUID, queryID)
				progressUpdate(channelUID, queryID, func(p *opProgress) {
					p.State = "failed"
					p.LastMsg = agg.note + "; " + summary
				})
				return nil, err
			}
		}
	}

	records := agg.build()

	// 请求被取消或总预算到期：立即收口已有结果，不让各环节再叠加等待
	if ctxErr := ctx.Err(); ctxErr != nil {
		if agg.hasData() {
			records.Partial = true
			progressUpdate(channelUID, queryID, func(p *opProgress) {
				p.State = "done"
				p.LastMsg = fmt.Sprintf("部分结果（%s）：条目 %d/%d：%s", interruptWord(ctxErr), agg.received, agg.sumNum, agg.note)
			})
			slog.Warn("录像目录查询被中断，返回部分结果",
				"device_id", deviceID, "target_id", targetID, "query_id", queryID, "reason", ctxErr.Error(),
				"note", agg.note, "received", agg.received, "sum_num", agg.sumNum)
			return &records, nil
		}
		summary := progressSummary(channelUID, queryID)
		if agg.note != "" {
			summary = agg.note + "; " + summary
		}
		progressUpdate(channelUID, queryID, func(p *opProgress) {
			p.State = "failed"
			p.LastMsg = interruptWord(ctxErr) + "; " + summary
		})
		if errors.Is(ctxErr, context.Canceled) {
			return nil, reason.ErrUsedLogic.WithMsg("录像目录查询已取消：" + summary)
		}
		return nil, errRecordQueryTimeoutRich(summary)
	}

	if !agg.hasData() && agg.frames > 0 {
		// 设备已应答（含 SumNum=0 的国标空响应）但没有任何录像：返回空清单而非超时错误
		progressUpdate(channelUID, queryID, func(p *opProgress) {
			p.State = "done"
			if agg.partial {
				p.LastMsg = agg.note
			}
		})
		return &records, nil
	}
	if !agg.hasData() {
		// 没有任何条目也没有任何应答：保持旧的「超时显式失败」语义，错误信息携带进度摘要
		summary := progressSummary(channelUID, queryID)
		if agg.note != "" {
			summary = agg.note + "; " + summary
		}
		progressUpdate(channelUID, queryID, func(p *opProgress) {
			p.State = "failed"
			p.LastMsg = summary
		})
		return nil, errRecordQueryTimeoutRich(summary)
	}
	progressUpdate(channelUID, queryID, func(p *opProgress) {
		p.State = "done"
		if agg.partial {
			p.LastMsg = fmt.Sprintf("部分结果：%d/%d 分片收齐，条目 %d/%d：%s", agg.done, agg.slices, agg.received, agg.sumNum, agg.note)
		}
	})
	if agg.partial {
		slog.Warn("录像目录查询返回部分结果",
			"device_id", deviceID, "target_id", targetID, "query_id", queryID, "note", agg.note,
			"received", agg.received, "sum_num", agg.sumNum, "slices", agg.done, "/", agg.slices)
	}
	return &records, nil
}

// interruptWord 请求中断原因的中文短语（进度 last_msg 用）
func interruptWord(err error) string {
	if errors.Is(err, context.Canceled) {
		return "请求已取消"
	}
	return "整体时间预算用尽"
}

// queryRecordSlice 查询单个时间分片并把条目并入 agg；只在「发送失败」时返回 error，
// 设备未收齐属于正常降级路径（agg.partial 标记）。分片在途登记在本函数返回时移除。
func (g *GB28181API) queryRecordSlice(ctx context.Context, dev *Device, agg *recordAggregate, channelUID, queryID, deviceID, targetID string, seg recordRange, recType string, timeout time.Duration) error {
	sn := sip.RandInt(100000, 999999)
	info := &recordList{
		deviceID:   deviceID,
		targetID:   targetID,
		channelUID: channelUID,
		queryID:    queryID,
		agg:        agg,
		sn:         sn,
		done:       make(chan struct{}),
		s:          seg.s,
		e:          seg.e,
		l:          new(sync.Mutex),
		seen:       make(map[string]struct{}),
	}
	_recordQueries.register(info)
	agg.beginSlice() // 新分片开始：实时计数清零（已完成分片的累计保留）
	// 条目仅在本分片生命周期内存在：超时/完成即移除，迟到回复找不到在途查询而被丢弃。
	defer _recordQueries.remove(info)

	// SIP 写入时限：不在共享连接上设置全局 deadline，发送放到独立 goroutine 里按上限等待；
	// 上下文结束（请求取消/总预算到期）也立即收口，避免写阻塞拖住整个请求。
	sendTimer := time.NewTimer(recordQuerySendTimeout)
	defer sendTimer.Stop()
	sent := make(chan error, 1)
	go func() {
		sent <- sendRecordInfoRequest(g.svr, dev, targetID, sn, seg.s, seg.e, recType)
	}()
	select {
	case err := <-sent:
		if err != nil {
			agg.mergeSlice(info)
			return err
		}
	case <-ctx.Done():
		agg.mergeSlice(info)
		return contextError(ctx.Err())
	case <-sendTimer.C:
		agg.mergeSlice(info)
		return reason.ErrUsedLogic.WithMsg("录像查询命令发送超时")
	}

	select {
	case <-info.done:
		agg.done++
	case <-ctx.Done():
		// 请求取消或总预算到期：收口本片已有条目，由调用方按部分结果返回
		agg.partial = true
		if agg.note == "" {
			agg.note = recordInterruptNote(ctx.Err())
		}
	case <-time.After(timeout):
		agg.partial = true
		if agg.note == "" {
			agg.note = fmt.Sprintf("分片[%s~%s]未在 %s 内收齐", time.Unix(seg.s, 0).Format("01-02 15:04"), time.Unix(seg.e, 0).Format("01-02 15:04"), timeout)
		}
	}
	agg.mergeSlice(info)
	return nil
}

// aggregateRecordInfo 将一帧 RecordInfo 响应聚合进对应的在途查询，收齐全部帧时返回完整结果。
// sender 为 SIP 发送方身份（From 头 user），必须与发起查询的设备/通道一致，否则丢弃该回复
// （返回 nil,false 且不再走任何全局兜底）。
func aggregateRecordInfo(sender string, msg *MessageRecordInfoResponse) (*Records, bool) {
	info := _recordQueries.match(sender, msg)
	if info == nil {
		slog.Warn("RecordInfo 回复无匹配的在途查询，丢弃",
			"sender", sender, "device_id", msg.DeviceID, "sn", msg.SN)
		return nil, false
	}
	info.l.Lock()
	// 分片已收口（调用方已取快照）：迟到帧一律丢弃，避免写到已失效的分片状态
	if info.closed {
		info.l.Unlock()
		return nil, false
	}
	// 防御性懒初始化：recordList 可能由测试/旧代码路径构造而未带 seen
	if info.seen == nil {
		info.seen = make(map[string]struct{})
	}
	added := 0
	for _, item := range msg.Item {
		// 按条目内容指纹去重：UDP 重传会让同一帧多次到达，重复条目必须跳过，
		// 否则 num 会被重复计数、data 出现重复时段，导致提前「收齐」且结果错乱。
		// 去重集合仅属于本片（跨片共享会与另一片的处理器构成数据竞争，也会把
		// 横跨分片边界的同一文件误判为重复而丢掉后半段）。
		key := recordItemKey(item)
		if _, dup := info.seen[key]; dup {
			continue
		}
		info.seen[key] = struct{}{}
		added++
		s, _ := time.ParseInLocation("2006-01-02T15:04:05", item.StartTime, time.Local)
		e, _ := time.ParseInLocation("2006-01-02T15:04:05", item.EndTime, time.Local)
		sint, eint := s.Unix(), e.Unix()
		if sint < info.s {
			sint = info.s
		}
		if eint > info.e {
			eint = info.e
		}
		// 分片窗口闭区间边界上的录像：落在窗口外/贴着边界的会被裁剪成空段（sint>=eint），
		// 只计入收齐判断不打进结果，避免时间轴出现 0 时长片段
		if eint <= sint {
			continue
		}
		info.data = append(info.data, recSeg{sint, eint, item.Type})
	}
	info.num += added
	info.frames++
	if msg.SumNum > info.lastSum {
		info.lastSum = msg.SumNum
	}
	complete := recordSliceComplete(info, msg)
	var records Records
	if complete {
		records = transRecordList(info.data)
		records.QueryID = info.queryID
		// 收齐即关 done（本锁内只关一次）；调用方据此结束等待并在锁内收口分片
		select {
		case <-info.done:
		default:
			close(info.done)
		}
	}
	// 帧到达即向整次检索上报当前分片实时计数（单分片检索期间也能看到真实比例）；
	// 在分片锁内调用：锁顺序固定为 分片锁 -> agg.mu -> 进度注册表锁。
	if info.agg != nil {
		info.agg.reportFrame(info.num, info.lastSum)
	}
	info.l.Unlock()

	if !complete {
		return nil, false
	}
	return &records, true
}

// recordSliceComplete 判定本分片是否已收齐设备声明的全部条目。
//
// GB/T 28181-2022 附录 M：设备无录像时回 SumNum=0 的空响应，应视为「无录像」收齐；
// 但只在「本片从未声明过条目」时成立——已收到 1/2 条后又来一帧空 SumNum=0 响应，
// 不能覆盖已知总数，否则会提前判定收齐并丢掉剩余条目。
func recordSliceComplete(info *recordList, msg *MessageRecordInfoResponse) bool {
	switch {
	case info.lastSum > 0:
		// 设备声明过总数（取各帧最大值），累计条目达到即收齐
		return info.num >= info.lastSum
	case info.num == 0:
		// 从未声明总数也没条目：SumNum=0 的空响应即国标空目录
		return len(msg.Item) == 0
	default:
		// 有条目却从未声明总数（设备违规）：不猜收齐，交给超时 + 部分结果兜底
		return false
	}
}

// recordItemKey 生成单条录像记录的指纹键，用于聚合去重。
// 组合多个字段以降低碰撞：FilePath 通常唯一，但部分设备不回填，故并入其余字段。
func recordItemKey(item RecordItem) string {
	return strings.Join([]string{
		item.DeviceID, item.StartTime, item.EndTime,
		item.Name, item.FilePath, item.Type,
	}, "|")
}

// sipMessageRecordInfo 处理设备上报的录像目录（RecordInfo）响应
func (g *GB28181API) sipMessageRecordInfo(ctx *sip.Context) {
	message := &MessageRecordInfoResponse{}
	body := ctx.Request.Body()
	if err := sip.XMLDecode(body, message); err != nil {
		// 部分设备 body 未声明编码且非 UTF-8，GBK 转码后重试
		if converted, cerr := sip.GbkToUtf8(body); cerr == nil {
			if err2 := sip.XMLDecode(converted, message); err2 != nil {
				slog.Warn("RecordInfo xml decode err", "err", err2)
				ctx.String(400, "xml err")
				return
			}
		} else {
			slog.Warn("RecordInfo xml decode err", "err", err)
			ctx.String(400, "xml err")
			return
		}
	}

	// sender 取值 SIP From 身份：回复必须来自发起查询的那台设备（或其通道编码）
	aggregateRecordInfo(ctx.DeviceID, message)
	ctx.String(200, "OK")
}

// Records Records
type Records struct {
	// 本次检索的操作身份（GET records/progress 的 query_id 凭据；请求未给时由服务端生成）
	QueryID string `json:"query_id,omitempty"`
	// 存在录像的天数
	DayTotal int          `json:"daynum"`
	TimeNum  int          `json:"timenum"`
	Data     []RecordDate `json:"list"`
	// Partial=true 表示清单不完整：设备未在预算内回全（或个别分片失败/未发起），
	// Data 为已收到的条目聚合。调用方按缺口自行决定重试或提示用户。
	Partial bool `json:"partial,omitempty"`
	// Received 去重后实际收到的条目数（全部分片合计）
	Received int `json:"received,omitempty"`
	// SumNum 各分片设备声称条目总数之和（未回应的分片记 0）
	SumNum int `json:"sum_num,omitempty"`
}

type RecordDate struct {
	// 日期
	Date string `json:"date"`
	// 时间段
	Items []RecordInfo `json:"items"`
}

type RecordInfo struct {
	Start int64 `json:"start" bson:"start"`
	End   int64 `json:"end" bson:"end"`
	// Type 该时段的录像类型（GB/T 28181-2022 A.2.4.5：time/alarm/manual 等；设备未回填时为空）。
	// 前端按类型着色展示；相邻但类型不同的时段不会被合并。
	Type string `json:"type,omitempty" bson:"-"`
}

// 将返回的多组数据合并：时间首尾相接且类型相同的时段合并（不同类型的录像在前端要分开着色，不能吞掉类型），
// 最后按照天返回数据，返回为某天内时间段列表（含录像类型）
func transRecordList(data []recSeg) Records {
	if len(data) == 0 {
		return Records{}
	}
	res := Records{}
	list := map[string][]RecordInfo{}
	sort.Slice(data, func(i, j int) bool {
		if data[i].start != data[j].start {
			return data[i].start < data[j].start
		}
		return data[i].typ < data[j].typ
	})
	newData := []recSeg{}
	newDataIE := recSeg{}

	for x, d := range data {
		if x == 0 {
			newDataIE = d
			continue
		}
		if d.start == newDataIE.end && d.typ == newDataIE.typ {
			newDataIE.end = d.end
		} else {
			newData = append(newData, newDataIE)
			newDataIE = d
		}
	}
	newData = append(newData, newDataIE)
	var cs, ce time.Time
	dates := []string{}
	for _, d := range newData {
		s := time.Unix(d.start, 0)
		e := time.Unix(d.end, 0)
		cs, _ = time.ParseInLocation("20060102", s.Format("20060102"), time.Local)
		for {
			ce = cs.Add(24 * time.Hour)
			if e.Unix() >= ce.Unix() {
				// 当前时段跨天
				if v, ok := list[cs.Format("2006-01-02")]; ok {
					list[cs.Format("2006-01-02")] = append(v, RecordInfo{
						Start: sip.Max(s.Unix(), cs.Unix()),
						End:   ce.Unix() - 1,
						Type:  d.typ,
					})
				} else {
					list[cs.Format("2006-01-02")] = []RecordInfo{
						{
							Start: sip.Max(s.Unix(), cs.Unix()),
							End:   ce.Unix() - 1,
							Type:  d.typ,
						},
					}
					dates = append(dates, cs.Format("2006-01-02"))
					res.DayTotal++
				}
				res.TimeNum++
				cs = ce
			} else {
				if v, ok := list[cs.Format("2006-01-02")]; ok {
					list[cs.Format("2006-01-02")] = append(v, RecordInfo{
						Start: sip.Max(s.Unix(), cs.Unix()),
						End:   e.Unix(),
						Type:  d.typ,
					})
				} else {
					list[cs.Format("2006-01-02")] = []RecordInfo{
						{
							Start: sip.Max(s.Unix(), cs.Unix()),
							End:   e.Unix(),
							Type:  d.typ,
						},
					}
					dates = append(dates, cs.Format("2006-01-02"))
					res.DayTotal++
				}
				res.TimeNum++
				break
			}
		}
	}
	resData := []RecordDate{}
	for _, date := range dates {
		resData = append(resData, RecordDate{
			Date:  date,
			Items: list[date],
		})
	}
	res.Data = resData
	return res
}
