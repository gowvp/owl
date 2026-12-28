package gbs

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sort"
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

// 每次检索只发一个 SIP RecordInfo，串行许可按注册设备（NVR）隔离。
// 时间范围为本地自然日，截止时间排他；不再拆分或限制历史年龄。
const RecordQueryTotalBudget = 45 * time.Second
const MaxRecordQueryDays = 3

// 保留为兼容常量，实际校验按自然日而非固定72小时。
const MaxRecordQuerySpan = MaxRecordQueryDays * 24 * time.Hour

var recordQueryTimeout = 15 * time.Second
var recordQuerySendTimeout = 5 * time.Second

func ValidateRecordRange(start, end time.Time) error {
	if !end.After(start) {
		return ErrRecordRangeInvalid
	}
	start = start.In(time.Local)
	last := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, MaxRecordQueryDays)
	if end.After(last) {
		return reason.ErrBadRequest.WithMsg("查询时间跨度超出上限（最多连续 3 个自然日）")
	}
	return nil
}

var sendRecordInfoRequest = func(ctx context.Context, srv *Server, dev *Device, targetID string, sn int, start, end int64, recType string) error {
	_, err := srv.wrapRequestContext(ctx, dev, sip.MethodMessage, &sip.ContentTypeXML, sip.GetRecordInfoXML(targetID, sn, start, end, recType))
	return err
}

type recordQuery struct {
	deviceID, targetID string
	source             string
	sn                 int
	// 每次查询独立消息 channel；突发超过缓冲时暂存到同一个查询的 backlog，
	// 不阻塞 SIP 接收，不开额外 goroutine，也不静默丢掉已经收到的回复。
	frames  chan *MessageRecordInfoResponse
	backlog []*MessageRecordInfoResponse
}
type recordQueries struct {
	mu      sync.Mutex
	entries map[int]*recordQuery
	next    int
}

var _recordQueries = &recordQueries{entries: make(map[int]*recordQuery), next: sip.RandInt(100000, 999999)}

// 依次分配唯一在途 SN，避免随机碰撞及短时间重用。
func (q *recordQueries) register(deviceID, targetID string, source net.Addr) *recordQuery {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		q.next++
		if q.next > 999999 {
			q.next = 100000
		}
		if q.entries[q.next] == nil {
			break
		}
	}
	info := &recordQuery{deviceID: deviceID, targetID: targetID, sn: q.next, frames: make(chan *MessageRecordInfoResponse, 256)}
	if source != nil {
		info.source = source.String()
	}
	q.entries[info.sn] = info
	return info
}
func (q *recordQueries) remove(info *recordQuery) []*MessageRecordInfoResponse {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.entries[info.sn] == info {
		delete(q.entries, info.sn)
	}
	pending := info.backlog
	info.backlog = nil
	return pending
}
func (q *recordQueries) takeBacklog(info *recordQuery) []*MessageRecordInfoResponse {
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := info.backlog
	info.backlog = nil
	return pending
}

// deliver 在注册表锁内投递，不做聚合/排序/网络等待。父设备回显、空 DeviceID 保持兼容，
// 但 From、目标及已登记的连接地址必须属于该查询。
func (q *recordQueries) deliver(sender string, msg *MessageRecordInfoResponse, source ...net.Addr) bool {
	if msg == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	i := q.entries[msg.SN]
	if i == nil {
		return false
	}
	if sender != i.deviceID && sender != i.targetID {
		return false
	}
	if msg.DeviceID != "" && msg.DeviceID != i.targetID && msg.DeviceID != i.deviceID {
		return false
	}
	if i.source != "" && (len(source) != 1 || source[0] == nil || source[0].String() != i.source) {
		return false
	}
	if len(i.backlog) > 0 {
		i.backlog = append(i.backlog, msg)
		return true
	}
	select {
	case i.frames <- msg:
	default:
		i.backlog = append(i.backlog, msg)
	}
	return true
}

type recSeg struct {
	start, end int64
	typ        string
}
type recordCollector struct {
	start, end              int64
	deviceID, targetID      string
	seen                    map[string]struct{}
	segments                []recSeg
	received, sumNum, pages int
	complete                bool
}

func (a *recordCollector) add(msg *MessageRecordInfoResponse) {
	a.pages++
	if msg.SumNum > a.sumNum {
		a.sumNum = msg.SumNum
	}
	for _, it := range msg.Item {
		if it.DeviceID != "" && it.DeviceID != a.targetID && it.DeviceID != a.deviceID {
			continue
		}
		key := recordItemKey(it)
		if _, ok := a.seen[key]; ok {
			continue
		}
		a.seen[key] = struct{}{}
		a.received++
		s, err := time.ParseInLocation("2006-01-02T15:04:05", it.StartTime, time.Local)
		if err != nil {
			continue
		}
		e, err := time.ParseInLocation("2006-01-02T15:04:05", it.EndTime, time.Local)
		if err != nil {
			continue
		}
		left, right := max(s.Unix(), a.start), min(e.Unix(), a.end)
		if left < right {
			a.segments = append(a.segments, recSeg{left, right, it.Type})
		}
	}
	a.complete = (a.sumNum > 0 && a.received >= a.sumNum) || (a.sumNum == 0 && a.received == 0 && len(msg.Item) == 0)
}
func (a *recordCollector) result(queryID string, partial bool) *Records {
	r := transRecordList(a.segments)
	r.QueryID = queryID
	r.Received = a.received
	r.SumNum = a.sumNum
	r.Partial = partial
	return &r
}

// QueryRecordInfo 同一注册设备串行查询；查询 goroutine 独占聚合状态，从独立 channel 收取回复。
// 发送失败和取消保留错误语义；回复等待到期（包括零回复）返回实际已收的非 nil 列表。
func (g *GB28181API) QueryRecordInfo(ctx context.Context, channelUID, deviceID, targetID string, start, end int64, recType, queryID string) (*Records, error) {
	if err := ValidateRecordRange(time.Unix(start, 0), time.Unix(end, 0)); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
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
	if targetID == "" {
		targetID = deviceID
	}
	queryID = strings.TrimSpace(queryID)
	if queryID == "" {
		queryID = uuid.NewString()
	}
	ctx, cancel := context.WithTimeout(ctx, RecordQueryTotalBudget)
	defer cancel()
	if !progressInit(channelUID, deviceID, &opProgress{QueryID: queryID, Op: "recordinfo", State: "queued", QueuedAt: time.Now().Unix()}) {
		return nil, reason.ErrUsedLogic.WithMsg("该 query_id 的录像检索仍在进行中，请更换 query_id 后重试")
	}
	fail := func(err error) (*Records, error) {
		progressUpdate(channelUID, queryID, func(p *opProgress) { p.State = "failed"; p.LastMsg = err.Error() })
		return nil, err
	}
	release, _, err := acquireDeviceOp(ctx, deviceID)
	if err != nil {
		return fail(err)
	}
	defer release()
	// 排队期间设备可能离线/重连，发送前再次读取连接。
	dev, ok = g.svr.memoryStorer.Load(deviceID)
	if !ok || !dev.IsOnline {
		return fail(ErrDeviceOffline)
	}
	info := _recordQueries.register(deviceID, targetID, dev.Source())
	defer _recordQueries.remove(info)
	sendCtx, stopSend := context.WithTimeout(ctx, recordQuerySendTimeout)
	err = sendRecordInfoRequest(sendCtx, g.svr, dev, targetID, info.sn, start, end, normalizeRecordType(recType))
	sendErr := sendCtx.Err()
	stopSend()
	if err != nil {
		if errors.Is(sendErr, context.DeadlineExceeded) {
			return fail(reason.ErrUsedLogic.WithMsg("录像查询命令发送超时"))
		}
		if errors.Is(sendErr, context.Canceled) {
			return fail(contextError(sendErr))
		}
		return fail(err)
	}
	a := recordCollector{start: start, end: end, deviceID: deviceID, targetID: targetID, seen: make(map[string]struct{})}
	update := func(state string) {
		progressUpdate(channelUID, queryID, func(p *opProgress) { p.State = state; p.Pages = a.pages; p.Items = a.received; p.SumNum = a.sumNum })
	}
	timer := time.NewTimer(recordQueryTimeout)
	defer timer.Stop()
	var timedOut bool
collect:
	for !a.complete {
		select {
		case msg := <-info.frames:
			a.add(msg)
			// 优先排空已在 channel 的帧，避免先处理 backlog 的空响应。
			for n := len(info.frames); n > 0; n-- {
				a.add(<-info.frames)
			}
			for _, m := range _recordQueries.takeBacklog(info) {
				a.add(m)
			}
			update("responding")
		case <-timer.C:
			timedOut = true
			break collect
		case <-ctx.Done():
			timedOut = true
			break collect
		}
	}
	// 摘除登记与投递互斥，之后没有发送方能再写这个 channel；排空已入队帧再收口。
	backlog := _recordQueries.remove(info)
	for {
		select {
		case msg := <-info.frames:
			a.add(msg)
		default:
			goto drained
		}
	}
drained:
	for _, m := range backlog {
		a.add(m)
	}
	if errors.Is(ctx.Err(), context.Canceled) && a.received == 0 {
		return fail(contextError(ctx.Err()))
	}
	partial := !a.complete
	if partial && timedOut {
		slog.Debug("录像目录等待超时，返回已收条目", "device_id", deviceID, "received", a.received, "sum_num", a.sumNum)
	}
	update("done")
	return a.result(queryID, partial), nil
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
	_recordQueries.deliver(ctx.DeviceID, message, ctx.Source)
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
	// Partial=true 表示清单不完整：设备未在预算内回全，
	// Data 为已收到的条目聚合。调用方按缺口自行决定重试或提示用户。
	Partial bool `json:"partial,omitempty"`
	// Received 去重后实际收到的条目数
	Received int `json:"received,omitempty"`
	// SumNum 设备声明的条目总数（未回应记 0）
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

// 相邻且同类型段合并，按本地自然日拆分；所有结束边界排他，不产生截止日零长度段。
func transRecordList(data []recSeg) Records {
	result := Records{Data: []RecordDate{}}
	sort.Slice(data, func(i, j int) bool {
		if data[i].start != data[j].start {
			return data[i].start < data[j].start
		}
		return data[i].typ < data[j].typ
	})
	merged := make([]recSeg, 0, len(data))
	seen := make(map[recSeg]struct{})
	for _, seg := range data {
		if seg.start >= seg.end {
			continue
		}
		if _, ok := seen[seg]; ok {
			continue
		}
		seen[seg] = struct{}{}
		if n := len(merged); n > 0 && merged[n-1].end == seg.start && merged[n-1].typ == seg.typ {
			merged[n-1].end = seg.end
		} else {
			merged = append(merged, seg)
		}
	}
	byDate := make(map[string][]RecordInfo)
	for _, seg := range merged {
		for start := seg.start; start < seg.end; {
			t := time.Unix(start, 0).In(time.Local)
			next := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, 1).Unix()
			end := min(seg.end, next)
			if end <= start {
				break
			}
			key := t.Format("2006-01-02")
			byDate[key] = append(byDate[key], RecordInfo{Start: start, End: end, Type: seg.typ})
			result.TimeNum++
			start = end
		}
	}
	dates := make([]string, 0, len(byDate))
	for date := range byDate {
		dates = append(dates, date)
	}
	sort.Strings(dates)
	for _, date := range dates {
		result.Data = append(result.Data, RecordDate{Date: date, Items: byDate[date]})
	}
	result.DayTotal = len(result.Data)
	return result
}
