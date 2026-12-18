package gbs

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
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

// recordList 一次录像目录查询的聚合状态
type recordList struct {
	// deviceID 请求发往的注册设备国标编码（SIP From 身份，回复必须来自同一台设备）
	deviceID string
	// targetID 录像归属的国标编码（NVR 子通道一般是通道编码）
	targetID string
	// channelUID 发起查询的平台通道 UID，用于进度归属校验
	channelUID string
	sn         int          // 本次查询 SN（随 RecordInfo 命令下发，设备须回显）
	resp       chan Records // 容量 1，聚合完整后由 handler 非阻塞投递
	num        int
	data       [][]int64
	l          *sync.Mutex
	s, e       int64
	// seen 已聚合条目的去重集合。GB28181 RecordInfo 走 UDP，同一响应帧可能
	// 被设备重传多次；按条目内容指纹去重，避免重复计数导致提前「收齐」或数据错乱。
	seen map[string]struct{}
}

// recordQueryTimeout 等待设备返回完整录像目录的最长时间
const recordQueryTimeout = 15 * time.Second

// recordQueries 进行中的录像目录查询集合（key 为 SN，值为同一 SN 的少量在途查询）。
// 关联规则（取代此前「SN-only 匹配」与「全平台仅一个在途查询」两条全局兜底）：
// 回复必须同时满足
//   1) 正在执行中：条目只在查询生命周期内存在，超时/完成即移除，迟到回复找不到条目被丢弃；
//   2) 来自发起该查询的设备：SIP From 身份等于注册设备编码或其目标通道编码；
//   3) SN 回显与查询一致；
//   4) 回复 XML 里的 DeviceID 为空、等于目标通道编码、或等于父设备编码（兼容把子通道回填为
//      父设备 ID 的固件——两者都指向同一台设备、同一次查询）。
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

// QueryRecordInfo 向设备查询录像目录，同步等待聚合结果
// channelUID: 发起查询的平台通道 UID（进度归属校验；为空时用通道/设备编码代替）
// deviceID: 注册设备的国标编码，用于定位 SIP 连接
// targetID: 录像归属的国标编码——NVR 子通道传通道编码，直连设备传设备编码
// recType: time=定时录像 event=事件录像，空值默认 time
func (g *GB28181API) QueryRecordInfo(channelUID, deviceID, targetID string, start, end int64, recType string) (*Records, error) {
	if end <= start {
		return nil, ErrRecordRangeInvalid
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

	sn := sip.RandInt(100000, 999999)
	info := &recordList{
		deviceID:   deviceID,
		targetID:   targetID,
		channelUID: channelUID,
		sn:         sn,
		resp:       make(chan Records, 1),
		s:          start,
		e:          end,
		l:          new(sync.Mutex),
		seen:       make(map[string]struct{}),
	}
	_recordQueries.register(info)
	// 条目仅在本次查询生命周期内存在：超时/完成即移除，迟到回复找不到在途查询而被丢弃。
	defer _recordQueries.remove(info)

	// 进度状态 + 设备串行队列（防并发丢响应超时 400）
	snStr := fmt.Sprintf("%d", sn)
	progressInit(channelUID, deviceID, &opProgress{SN: snStr, Op: "recordinfo", State: "queued", QueuedAt: time.Now().Unix()})
	release, _, qerr := acquireDeviceOp(deviceID)
	if qerr != nil {
		progressUpdate(channelUID, snStr, func(p *opProgress) {
			p.State = "failed"
			p.LastMsg = qerr.Error()
		})
		return nil, qerr
	}
	defer release()

	progressUpdate(channelUID, snStr, func(p *opProgress) {
		p.State = "sent"
		p.SentAt = time.Now().Unix()
	})
	_, err := g.svr.wrapRequest(dev, sip.MethodMessage, &sip.ContentTypeXML, sip.GetRecordInfoXML(targetID, sn, start, end, recType))
	if err != nil {
		progressUpdate(channelUID, snStr, func(p *opProgress) {
			p.State = "failed"
			p.LastMsg = err.Error()
		})
		return nil, err
	}

	select {
	case records := <-info.resp:
		progressUpdate(channelUID, snStr, func(p *opProgress) { p.State = "done" })
		return &records, nil
	case <-time.After(recordQueryTimeout):
		summary := progressSummary(channelUID, snStr)
		progressUpdate(channelUID, snStr, func(p *opProgress) {
			p.State = "failed"
			p.LastMsg = summary
		})
		return nil, errRecordQueryTimeoutRich(summary)
	}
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
	// 防御性懒初始化：recordList 可能由测试/旧代码路径构造而未带 seen
	if info.seen == nil {
		info.seen = make(map[string]struct{})
	}
	added := 0
	for _, item := range msg.Item {
		// 按条目内容指纹去重：UDP 重传会让同一帧多次到达，重复条目必须跳过，
		// 否则 num 会被重复计数、data 出现重复时段，导致提前「收齐」且结果错乱。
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
		info.data = append(info.data, []int64{sint, eint})
	}
	info.num += added
	complete := msg.SumNum > 0 && info.num >= msg.SumNum
	var records Records
	if complete {
		records = transRecordList(info.data)
		records.Sn = msg.SN
	}
	info.l.Unlock()

	// 进度按该查询的归属更新（同一 SN 下不同查询互不影响）
	progressUpdate(info.channelUID, fmt.Sprintf("%d", info.sn), func(p *opProgress) {
		p.Pages++
		p.Items += added
		p.SumNum = msg.SumNum
		p.State = "responding"
	})
	if !complete {
		return nil, false
	}
	// 收齐后直接投递给等待中的调用方（容量 1，竞争时保留首个）
	select {
	case info.resp <- records:
	default:
	}
	return &records, true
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
	// 本次查询 SN（供 progress 端点轮询进度）
	Sn int `json:"sn,omitempty"`
	// 存在录像的天数
	DayTotal int          `json:"daynum"`
	TimeNum  int          `json:"timenum"`
	Data     []RecordDate `json:"list"`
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
}

// 将返回的多组数据合并，时间连续的进行合并，最后按照天返回数据，返回为某天内时间段列表
func transRecordList(data [][]int64) Records {
	if len(data) == 0 {
		return Records{}
	}
	res := Records{}
	list := map[string][]RecordInfo{}
	sort.Slice(data, func(i, j int) bool {
		return data[i][0] < data[j][0]
	})
	newData := [][]int64{}
	newDataIE := []int64{}

	for x, d := range data {
		if x == 0 {
			newDataIE = d
			continue
		}
		if d[0] == newDataIE[1] {
			newDataIE[1] = d[1]
		} else {
			newData = append(newData, newDataIE)
			newDataIE = d
		}
	}
	newData = append(newData, newDataIE)
	var cs, ce time.Time
	dates := []string{}
	for _, d := range newData {
		s := time.Unix(d[0], 0)
		e := time.Unix(d[1], 0)
		cs, _ = time.ParseInLocation("20060102", s.Format("20060102"), time.Local)
		for {
			ce = cs.Add(24 * time.Hour)
			if e.Unix() >= ce.Unix() {
				// 当前时段跨天
				if v, ok := list[cs.Format("2006-01-02")]; ok {
					list[cs.Format("2006-01-02")] = append(v, RecordInfo{
						Start: sip.Max(s.Unix(), cs.Unix()),
						End:   ce.Unix() - 1,
					})
				} else {
					list[cs.Format("2006-01-02")] = []RecordInfo{
						{
							Start: sip.Max(s.Unix(), cs.Unix()),
							End:   ce.Unix() - 1,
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
					})
				} else {
					list[cs.Format("2006-01-02")] = []RecordInfo{
						{
							Start: sip.Max(s.Unix(), cs.Unix()),
							End:   e.Unix(),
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
