package gbs

import (
	"log/slog"
	"sync/atomic"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

// 本文件实现 GB/T 28181-2022 9.4「报警事件通知和分发」的报警事件接收侧：
// 报警源设备（含 NVR 的报警输入通道，类型编码 134）在报警事件产生时，通过 MESSAGE
// 方法（CmdType=Alarm）向平台主动上报；平台解析标准字段后经注册的分发函数持久化并
// 通知用户端，再按 9.4.3.2/A.2.6.3 向源设备回送报警通知应答命令。
//
// 标准 9.11 的 SUBSCRIBE/NOTIFY 订阅机制属于事件观察者的可选增强，设备自主上报
// （9.4）为必选路径，本实现覆盖 9.4 接收侧全链路。

// MessageAlarmResponse 报警事件通知命令（MESSAGE CmdType=Alarm）的 XML 结构，
// 字段定义见 GB/T 28181-2022 9.4.3.1 与 A.2.5.3：命令类型（CmdType）、命令序列号（SN）、
// 设备编码（DeviceID）、报警级别（AlarmPriority）、报警时间（AlarmTime）、报警方式
// （AlarmMethod）、经度（Longitude）、纬度（Latitude），扩展报警类型（AlarmType）、
// 报警类型参数（AlarmTypeParam）。
// 根元素不做强制（各设备实现存在 Response/Notify 差异），按子元素匹配。
type MessageAlarmResponse struct {
	CmdType          string `xml:"CmdType"`
	SN               int    `xml:"SN"`
	DeviceID         string `xml:"DeviceID"`
	AlarmPriority    string `xml:"AlarmPriority"`
	AlarmTime        string `xml:"AlarmTime"`
	AlarmMethod      string `xml:"AlarmMethod"`
	AlarmDescription string `xml:"AlarmDescription"`
	Longitude        string `xml:"Longitude"`
	Latitude         string `xml:"Latitude"`
	// 标准 A.2.5.3：扩展报警类型与参数位于 <Info> 子节点（可多条），
	// 个别设备写在顶层——两处都收，Info 优先。
	AlarmType      string      `xml:"AlarmType"`
	AlarmTypeParam string      `xml:"AlarmTypeParam"`
	Info           []AlarmInfo `xml:"Info"`
}

// AlarmInfo 报警通知里的 <Info> 子节点（标准 A.2.5.3）
type AlarmInfo struct {
	AlarmType      string `xml:"AlarmType"`
	AlarmTypeParam string `xml:"AlarmTypeParam"`
}

// firstAlarmInfo 取首条携带 AlarmType 的 Info
func (m *MessageAlarmResponse) firstAlarmInfo() (typ, param string) {
	for _, info := range m.Info {
		if info.AlarmType != "" || info.AlarmTypeParam != "" {
			return info.AlarmType, info.AlarmTypeParam
		}
	}
	return "", ""
}

// AlarmEvent 按标准解析后的报警事件，交给分发函数（web 层）做持久化与用户端通知。
// AlarmPriority 报警级别（1-一级警情 ~ 4-四级警情）；AlarmMethod 报警方式
// （1-电话报警 2-设备报警 3-短信报警 4-GPS报警 5-视频报警 6-设备故障报警 7-其他报警）；
// AlarmType/AlarmTypeParam 为扩展报警类型及参数（取值随 AlarmMethod 变化，见 A.2.5.3）。
type AlarmEvent struct {
	DeviceID         string // 报警源设备的国标编码
	AlarmPriority    string // 报警级别
	AlarmTime        string // 设备上报的报警时间（原始字符串，格式随设备实现）
	AlarmMethod      string // 报警方式
	AlarmDescription string // 报警描述（可选，如 Local Channel05 Motion）
	Longitude        string // 经度
	Latitude         string // 纬度
	AlarmType        string // 扩展报警类型
	AlarmTypeParam   string // 报警类型参数
	SN               int    // 命令序列号（应答命令需回显）
}

// alarmTarget 找到报警源对应的 SIP 目标，并优先结合请求来源地址（ctx.Source）解析：
//  1. DeviceID 直接命中在线设备（直连设备）；
//  2. NVR 子通道编码回溯所属在线设备的通道，同一通道编码在多设备重复时优先请求来源所属设备；
//  3. 编码未注册/不在内存通道表时，按请求来源地址回到实际发送设备的设备目标；
//  4. 仍无来源匹配再退回任意持有该通道的在线设备。
func (g *GB28181API) alarmTarget(ctx *sip.Context, deviceID string) (Targeter, bool) {
	var src string
	if ctx != nil && ctx.Source != nil {
		src = ctx.Source.String()
	}
	if ipc, ok := g.svr.memoryStorer.Load(deviceID); ok && ipc.IsOnline {
		return ipc, true
	}
	var byChannel, bySource, firstChannel Targeter
	g.svr.memoryStorer.RangeDevices(func(_ string, dev *Device) bool {
		if !dev.IsOnline {
			return true
		}
		sameSource := src != "" && dev.Source() != nil && dev.Source().String() == src
		if sameSource && bySource == nil {
			bySource = dev
		}
		if ch, ok := dev.Channels.Load(deviceID); ok {
			if firstChannel == nil {
				firstChannel = ch
			}
			if sameSource {
				byChannel = ch
				return false
			}
		}
		return true
	})
	switch {
	case byChannel != nil:
		return byChannel, true
	case bySource != nil:
		return bySource, true
	case firstChannel != nil:
		return firstChannel, true
	}
	return nil, false
}

// alarmFunc 报警事件分发函数引用，由 api 层在持久化与 WebSocket 初始化后注入。
// 与 internal/notify 的广播函数同模式（atomic.Value + 类型断言加载）。
var alarmFunc atomic.Value

// SetAlarmFunc 注册报警事件分发函数。分发函数返回 error 时，平台按 A.2.6.3 向
// 源设备回送 Result=ERROR 的应答命令。
func SetAlarmFunc(fn func(ev *AlarmEvent) error) {
	alarmFunc.Store(fn)
}

// dispatchAlarm 调用已注册的分发函数；未注册时静默返回（与 internal/notify 一致，
// 供单元测试与未启用 Web 层的嵌入场景）。
func dispatchAlarm(ev *AlarmEvent) error {
	if fn, ok := alarmFunc.Load().(func(*AlarmEvent) error); ok && fn != nil {
		return fn(ev)
	}
	return nil
}

// sipMessageAlarm 处理报警事件通知（MESSAGE CmdType=Alarm，路由注册见 server.go）。
// 流程：解析标准字段 → 分发函数（持久化+通知）→ 按 9.4.3.2 回送报警通知应答命令
// （MESSAGE，CmdType=Alarm，SN/DeviceID 回显，Result=OK/ERROR）→ SIP 层 200 OK。
func (g *GB28181API) sipMessageAlarm(ctx *sip.Context) {
	var msg MessageAlarmResponse
	if err := sip.XMLDecode(ctx.Request.Body(), &msg); err != nil {
		slog.Error("Alarm unmarshal xml", "err", err)
		ctx.String(400, "xml err")
		return
	}
	if msg.DeviceID == "" {
		slog.Error("Alarm missing DeviceID", "body", string(ctx.Request.Body()))
		ctx.String(400, "missing DeviceID")
		return
	}

	alarmType, alarmTypeParam := msg.firstAlarmInfo()
	if alarmType == "" {
		alarmType, alarmTypeParam = msg.AlarmType, msg.AlarmTypeParam
	}
	ev := &AlarmEvent{
		DeviceID:         msg.DeviceID,
		AlarmPriority:    msg.AlarmPriority,
		AlarmTime:        msg.AlarmTime,
		AlarmMethod:      msg.AlarmMethod,
		AlarmDescription: msg.AlarmDescription,
		Longitude:        msg.Longitude,
		Latitude:         msg.Latitude,
		AlarmType:        alarmType,
		AlarmTypeParam:   alarmTypeParam,
		SN:               msg.SN,
	}
	slog.Info("收到报警事件", "device_id", msg.DeviceID, "priority", msg.AlarmPriority,
		"method", msg.AlarmMethod, "type", alarmType, "type_param", alarmTypeParam,
		"desc", msg.AlarmDescription, "alarm_time", msg.AlarmTime)

	result := "OK"
	if err := dispatchAlarm(ev); err != nil {
		slog.Error("报警事件分发失败", "device_id", msg.DeviceID, "err", err)
		result = "ERROR"
	}

	// 9.4.3.2 报警通知应答命令：以 MESSAGE 回送源设备（SN/DeviceID 回显，Result 反映处理结果）
	if target, ok := g.alarmTarget(ctx, msg.DeviceID); ok {
		if _, err := g.svr.wrapRequest(target, sip.MethodMessage, &sip.ContentTypeXML,
			sip.GetAlarmResponseXML(msg.SN, msg.DeviceID, result)); err != nil {
			slog.Warn("报警通知应答发送失败", "device_id", msg.DeviceID, "err", err)
		}
	} else {
		slog.Warn("报警源设备不在内存路由表，跳过应用层应答", "device_id", msg.DeviceID)
	}
	ctx.String(200, "OK")
}
