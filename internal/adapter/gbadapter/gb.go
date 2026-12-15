package gbadapter

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/pkg/gbs"
)

var _ ipc.Protocoler = (*Adapter)(nil)

type Adapter struct {
	adapter ipc.Adapter
	gbs     *gbs.Server
	smsCore sms.Core
}

// DeleteDevice implements ipc.Protocoler.
func (a *Adapter) DeleteDevice(ctx context.Context, device *ipc.Device) error {
	return nil
}

func NewAdapter(adapter ipc.Adapter, gbs *gbs.Server, smsCore sms.Core) *Adapter {
	return &Adapter{adapter: adapter, gbs: gbs, smsCore: smsCore}
}

// InitDevice implements ipc.Protocoler.
func (a *Adapter) InitDevice(ctx context.Context, device *ipc.Device) error {
	return nil
}

// OnStreamChanged implements ipc.Protocoler.
// 实时流注销时停止实时播放并更新状态，保留该通道的录像回放和下载。
// GB28181 协议的 stream 就是 channel.ID，app 固定为 rtp
func (a *Adapter) OnStreamChanged(ctx context.Context, app, stream string) error {
	ch, err := a.adapter.GetChannel(ctx, stream)
	if err != nil {
		return err
	}
	// 更新播放状态为 false
	if err := a.adapter.UpdatePlayingByID(ctx, ch.ID, false); err != nil {
		return err
	}
	live := 0
	return a.gbs.StopPlay(ctx, &gbs.StopPlayInput{Channel: ch, T: &live})
}

// OnStreamNotFound implements ipc.Protocoler.
//
// ZLM 在"有人拉流但流不存在"时回调本钩子触发国标设备推流。关键点：ZLM 对钩子有超时
// （hook.timeoutSec，常见仅 10s），而 gbs.Play 要同步走完 openRtpServer + SIP INVITE +
// 等设备应答 + ACK。设备稍慢或抖动（尤其多通道共用一把 device.playMutex 时互相排队），
//  handler 就会超过钩子超时 → ZLM 判失败 → 前端播放失败 → 用户被迫反复"点开"才出画面
// （即"实时视频要点开三次才能播"）。
//
// 因此这里把前置查询在请求 ctx 内同步完成（结果在起 goroutine 前已取好），随后把真正
// 的拉流 INVITE 放进后台 goroutine，钩子立即应答；ZLM 转为正常等待流出现即可，不再被
// 钩子超时卡死。异步拉流的失败仅记录日志（钩子已应答，无法再回传错误）。
func (a *Adapter) OnStreamNotFound(ctx context.Context, app string, stream string) error {
	ch, err := a.adapter.GetChannel(ctx, stream)
	if err != nil {
		return err
	}

	dev, err := a.adapter.GetDevice(ctx, ch.DID)
	if err != nil {
		return err
	}

	svr, err := a.smsCore.GetMediaServer(ctx, sms.DefaultMediaServerID)
	if err != nil {
		return err
	}

	input := &gbs.PlayInput{
		Channel:    ch,
		StreamMode: dev.StreamMode,
		SMS:        svr,
	}
	go func() {
		if err := a.gbs.Play(input); err != nil {
			slog.Info("gbadapter: OnStreamNotFound 异步拉流失败", "stream", stream, "err", err)
		}
	}()
	return nil
}

// QueryCatalog implements ipc.Protocoler.
func (a *Adapter) QueryCatalog(ctx context.Context, device *ipc.Device) error {
	return a.gbs.QueryCatalog(device.DeviceID)
}

// StartPlay implements ipc.Protocoler.
func (a *Adapter) StartPlay(ctx context.Context, device *ipc.Device, channel *ipc.Channel) (*ipc.PlayResponse, error) {
	panic("unimplemented")
}

// StopPlay 通过 SIP BYE 通知设备停止推流，并关闭 ZLM 的 RTP 接收端口
func (a *Adapter) StopPlay(ctx context.Context, device *ipc.Device, channel *ipc.Channel) error {
	return a.gbs.StopPlay(ctx, &gbs.StopPlayInput{Channel: channel})
}

// ValidateDevice implements ipc.Protocoler.
func (a *Adapter) ValidateDevice(ctx context.Context, device *ipc.Device) error {
	return nil
}

// PTZControl implements ipc.Protocoler.
// GB28181 协议云台控制实现
func (a *Adapter) PTZControl(ctx context.Context, device *ipc.Device, channel *ipc.Channel, cmd ipc.PTZCommand) error {
	// 检查是否为海康摄像头（通过 manufacturer 判断）
	isHikvision := device.Ext.Manufacturer == "Hikvision"

	if isHikvision {
		// 海康摄像头使用结构化 PTZ 命令格式
		return a.hikPTZControlStructured(device, channel, cmd)
	}

	// 其他厂家使用标准十六进制字符串格式
	return a.standardPTZControl(device, channel, cmd)
}

// hikPTZControlStructured 海康摄像头结构化 PTZ 控制
func (a *Adapter) hikPTZControlStructured(device *ipc.Device, channel *ipc.Channel, cmd ipc.PTZCommand) error {
	var code string
	speed := max(
		// 将 0-1 转换为 1-8
		int(cmd.Speed*8), 1)
	if speed > 8 {
		speed = 8
	}

	switch cmd.Action {
	case "continuous":
		// 映射方向到海康的代码（尝试小写）
		switch cmd.Direction {
		case "up":
			code = "up"
		case "down":
			code = "down"
		case "left":
			code = "left"
		case "right":
			code = "right"
		case "upleft":
			code = "upleft"
		case "upright":
			code = "upright"
		case "downleft":
			code = "downleft"
		case "downright":
			code = "downright"
		case "zoomin":
			code = "zoomin"
		case "zoomout":
			code = "zoomout"
		default:
			return fmt.Errorf("不支持的方向: %s", cmd.Direction)
		}
	case "stop":
		code = "stop"
	default:
		return fmt.Errorf("不支持的动作类型: %s", cmd.Action)
	}

	// 发送结构化 PTZ 命令
	// 第一个参数是设备内部 ID（用于查找设备对象）
	// 第二个参数是通道国标编码（用于 XML 中的 DeviceID 字段）
	return a.gbs.SendPTZCommandStructured(device.ID, channel.ChannelID, code, speed)
}

// standardPTZControl 标准 GB28181 PTZ 控制（十六进制字符串格式）
func (a *Adapter) standardPTZControl(device *ipc.Device, channel *ipc.Channel, cmd ipc.PTZCommand) error {
	var ptzCmd string

	// 根据动作类型构建 PTZ 命令
	switch cmd.Action {
	case "continuous":
		// 连续移动
		ptzCmd = gbs.BuildContinuousMove(cmd.Direction, cmd.Speed)
		if ptzCmd == "" {
			return fmt.Errorf("不支持的方向: %s", cmd.Direction)
		}
	case "stop":
		// 停止移动
		ptzCmd = gbs.BuildStop()
	default:
		return fmt.Errorf("GB28181 暂不支持的动作类型: %s，仅支持 continuous 和 stop", cmd.Action)
	}

	// 发送 PTZ 命令到设备
	// 使用通道的 DeviceID（国标编码）作为目标
	return a.gbs.PTZControl(device.DeviceID, channel.ChannelID, ptzCmd)
}
