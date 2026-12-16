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
	sn   int          // 本次查询 SN（SN-only 匹配兜底用）
	resp chan Records // 容量 1，聚合完整后由 handler 非阻塞投递
	num  int
	data [][]int64
	l    *sync.Mutex
	s, e int64
	// seen 已聚合条目的去重集合。GB28181 RecordInfo 走 UDP，同一响应帧可能
	// 被设备重传多次；按条目内容指纹去重，避免重复计数导致提前「收齐」或数据错乱。
	seen map[string]struct{}
}

// recordListStore 进行中的录像目录查询集合，key 为 设备ID+SN
var _recordList = &sync.Map{}

// recordQueryTimeout 等待设备返回完整录像目录的最长时间
const recordQueryTimeout = 15 * time.Second

func recordKey(deviceID string, sn int) string {
	return fmt.Sprintf("%s%d", deviceID, sn)
}

// QueryRecordInfo 向设备查询录像目录，同步等待聚合结果
// deviceID: 注册设备的国标编码，用于定位 SIP 连接
// targetID: 录像归属的国标编码——NVR 子通道传通道编码，直连设备传设备编码
// recType: time=定时录像 event=事件录像，空值默认 time
func (g *GB28181API) QueryRecordInfo(deviceID, targetID string, start, end int64, recType string) (*Records, error) {
	if end <= start {
		return nil, ErrRecordRangeInvalid
	}
	dev, ok := g.svr.memoryStorer.Load(deviceID)
	if !ok || !dev.IsOnline {
		return nil, ErrDeviceOffline
	}

	sn := sip.RandInt(100000, 999999)
	info := &recordList{
		sn:   sn,
		resp: make(chan Records, 1),
		s:    start,
		e:    end,
		l:    new(sync.Mutex),
		seen: make(map[string]struct{}),
	}
	key := recordKey(targetID, sn)
	_recordList.Store(key, info)
	// 部分 NVR 响应时回填父设备 ID 而非通道 ID，注册兜底 key
	if targetID != deviceID {
		_recordList.Store(recordKey(deviceID, sn), info)
	}
	defer func() {
		_recordList.Delete(key)
		if targetID != deviceID {
			_recordList.Delete(recordKey(deviceID, sn))
		}
	}()

	// 进度状态 + 设备串行队列（防并发丢响应超时 400）
	prog := &opProgress{SN: fmt.Sprintf("%d", sn), Op: "recordinfo", State: "queued", QueuedAt: time.Now().Unix()}
	progressSet(prog)
	release, _, qerr := acquireDeviceOp(deviceID)
	if qerr != nil {
		prog.State = "failed"
		prog.LastMsg = qerr.Error()
		progressSet(prog)
		return nil, qerr
	}
	defer release()

	prog.State = "sent"
	prog.SentAt = time.Now().Unix()
	_, err := g.svr.wrapRequest(dev, sip.MethodMessage, &sip.ContentTypeXML, sip.GetRecordInfoXML(targetID, sn, start, end, recType))
	if err != nil {
		prog.State = "failed"
		prog.LastMsg = err.Error()
		progressSet(prog)
		return nil, err
	}

	select {
	case records := <-info.resp:
		prog.State = "done"
		progressSet(prog)
		return &records, nil
	case <-time.After(recordQueryTimeout):
		prog.State = "failed"
		prog.LastMsg = progressSummary(prog.SN)
		progressSet(prog)
		return nil, errRecordQueryTimeoutRich(progressSummary(prog.SN))
	}
}

// aggregateRecordInfo 将一帧 RecordInfo 响应聚合进进行中的查询，收齐全部帧时返回完整结果
func aggregateRecordInfo(msg *MessageRecordInfoResponse) (*Records, bool) {
	v, ok := _recordList.Load(recordKey(msg.DeviceID, msg.SN))
	if !ok {
		// 兜底一：SN-only 匹配——部分固件回显 SN 正确但 DeviceID 填错（父设备/他通道），
		// SN 全局唯一（随机 6 位），按 SN 单独匹配接受该响应，无串话风险。
		_recordList.Range(func(_, val any) bool {
			if info, ok := val.(*recordList); ok && info.sn == msg.SN {
				v = info
				ok = true
				return false
			}
			return true
		})
	}
	if !ok {
		// 兜底二：全平台仅一个在途查询时接受错标 SN 的响应（缓存重放场景）
		var single any
		count := 0
		_recordList.Range(func(_, val any) bool {
			single = val
			count++
			return true
		})
		if count != 1 {
			return nil, false
		}
		v = single
	}
	info := v.(*recordList)
	info.l.Lock()
	defer info.l.Unlock()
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
	if prog, ok := progressGet(fmt.Sprintf("%d", msg.SN)); ok {
		prog.Pages++
		prog.Items += added
		prog.SumNum = msg.SumNum
		prog.State = "responding"
		progressSet(prog)
	}
	if msg.SumNum > 0 && info.num >= msg.SumNum {
		records := transRecordList(info.data)
		records.Sn = msg.SN
		return &records, true
	}
	return nil, false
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

	if records, complete := aggregateRecordInfo(message); complete {
		if v, ok := _recordList.Load(recordKey(message.DeviceID, message.SN)); ok {
			info := v.(*recordList)
			select {
			case info.resp <- *records:
			default:
			}
		}
	}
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
