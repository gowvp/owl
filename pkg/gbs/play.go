package gbs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	wsnotify "github.com/gowvp/owl/internal/notify"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/gowvp/owl/pkg/zlm"
	sdp "github.com/panjjo/gosdp"
)

const (
	// openRTPServerRetryAttempts openRtpServer 因 "stream already exists" 冲突时的重试次数。
	// ZLM 释放旧流需要时间，单次固定 sleep 重试不可靠，改为多次带间隔重试。
	openRTPServerRetryAttempts = 4
	// openRTPServerRetryDelay 每次冲突重试前的等待，给 ZLM 留出清理时间。
	openRTPServerRetryDelay = 300 * time.Millisecond

	// playInviteWaitWindow SIP 事务 idle 超时（20s，INVITE 单次发送、无应用层重传，
	// 见 sipPlayPush2）+ 余量：超过该窗口仍无应答的 INVITE 视为失败，streams 条目成为
	// 僵尸，下一次 Play 清理后重拉。
	playInviteWaitWindow = 25 * time.Second
	// playMediaGraceWindow 设备应答 200 OK 后，给设备建立媒体连接（TCP 被动模式下
	// 设备→平台拨号 + PS 流启动可能耗时数秒）留出时间；窗口内认为设备正在推流，
	// 并发 Play 直接复用。窗口后 ZLM 仍未收到流（Stream 未置位）则按僵尸处理，允许重拉。
	playMediaGraceWindow = 15 * time.Second
)

// playReusable 判断已存在的 streams 条目能否被当前 Play 复用（无需停掉重拉）。
// 纯函数便于单测；调用方（Play）持有 ch.device.playMutex，判定期间无并发写。
func playReusable(s *Streams, now time.Time) bool {
	if s == nil || s.invitedAt.IsZero() || s.ended.Load() {
		return false
	}
	age := now.Sub(s.invitedAt)
	if s.Resp != nil {
		// 已应答：媒体宽限期内、或 ZLM 已确认收到流，视为健康
		return age < playMediaGraceWindow || s.Stream
	}
	// 未应答：INVITE 仍在进行中（SIP 事务窗口内）
	return age < playInviteWaitWindow
}

type PlayInput struct {
	Channel    *ipc.Channel
	SMS        *sms.MediaServer
	StreamMode int8
	// Context is optional; active TCP handshake respects caller cancellation.
	Context context.Context
	// T: 0=实时播放（默认）, 1=录像回放, 2=录像下载；T>=1 时 StartTime/EndTime 生效
	T         int
	StartTime int64 // 回放/下载起始时间，Unix 秒
	EndTime   int64 // 回放/下载结束时间，Unix 秒
	// HistorySDPSession 覆盖历史流（T>=1）SDP 的会话名 s=。缺省：T=1→"Playback"、T=2→"Download"。
	// 用于"下载回退"：部分设备不支持 Download 命令（收 INVITE 回 200 却从不推流），但支持
	// Playback；此时仍以 T=2 走下载链路（流 ID / 归档目录 / 任务标记都不变），只把 SDP 会话名
	// 换成 Playback 诱使设备推流录制。留空则按 T 取默认会话名，行为与旧版完全一致。
	HistorySDPSession string
}

// historySession 历史流 SDP 会话名：优先取覆盖值，为空回退默认值。
func historySession(override, def string) string {
	if override != "" {
		return override
	}
	return def
}

type StopPlayInput struct {
	Channel *ipc.Channel
	// T 指定要停止的流类型：0=实时 1=回放 2=下载。
	// 留空（默认零值）时会停止该通道的所有类型流，便于"一键停止"与清理。
	T *int
}

// stopPlay 不加锁的停止播放。
// 同一通道可能同时存在实时预览流与历史流（回放/下载），key 带类型后缀，
// 因此这里按需停止单个类型；T=nil 时停止该通道的全部类型流（实时+回放+下载），
// 但绝不误伤同设备的其他通道（见 matchStopTarget）。
func (g *GB28181API) stopPlay(ch *Channel, in *StopPlayInput) error {
	prefix := "play:" + in.Channel.DeviceID + ":"
	stopped := 0
	var firstErr error

	// 收集并删除匹配的流，避免在 Range 中直接 Delete 引发并发问题
	type entry struct {
		key    string
		stream *Streams
	}
	var targets []entry
	g.streams.Range(func(key string, stream *Streams) bool {
		if !strings.HasPrefix(key, prefix) {
			return true
		}
		if matchStopTarget(key, prefix, in.Channel.ID, in.T) {
			targets = append(targets, entry{key, stream})
		}
		return true
	})

	// 关闭各流对应的 ZLM RTP 接收端口，立即把端口还给端口池。端口池容量有限
	//（如 zlm.ini rtp_proxy port_range 仅 100 个端口），僵尸/失败流残留占口会
	// 耗尽端口池，令新拉流报 "none reserved port in pool"（2026-12-15 真机实测）。
	var defaultSvr *sms.MediaServer
	if len(targets) > 0 {
		if svr, gerr := g.svr.mediaService.GetMediaServer(context.Background(), sms.DefaultMediaServerID); gerr == nil {
			defaultSvr = svr
		}
	}
	for _, t := range targets {
		t.stream.ended.Store(true)
		g.streams.Delete(t.key)
		stopped++
		node := defaultSvr
		if t.stream.playbackMedia != nil {
			node = t.stream.playbackMedia
		}
		if streamID := strings.TrimPrefix(t.key, prefix); streamID != "" && node != nil {
			if _, cerr := g.sms.CloseRTPServer(node, zlm.CloseRTPServerRequest{StreamID: streamID}); cerr != nil {
				slog.Debug("stopPlay: 关闭 ZLM RTP 服务器失败", "stream_id", streamID, "err", cerr)
			}
		}
		if t.stream.Resp == nil {
			// INVITE 尚未收到 200 OK，跳过 BYE
			slog.Debug("stopPlay: Resp 为空，跳过 BYE", "key", t.key)
			continue
		}
		req := t.stream.dialogRequest(sip.MethodBYE)
		req.SetDestination(ch.Source())
		req.SetConnection(ch.Conn())
		// 忽略响应，此处必须尽快返回
		if _, err := g.svr.Request(req); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if stopped == 0 {
		slog.Debug("stopPlay: 流不存在，跳过",
			"device_id", in.Channel.DeviceID, "channel_id", in.Channel.ChannelID)
	}
	return firstErr
}

// matchStopTarget 判断 key 对应的 streams 条目是否应被 stopPlay 停止。
// T=nil 时仅匹配该通道的全部类型流（实时 + 回放 + 下载）——不能误伤同设备的
// 其他通道：旧实现按 DeviceID 前缀匹配整个设备，任何一次 stopPlay（含 Play 内部
// 的"先停止再播放"）都会把该设备所有在播流一并 BYE 掉。
func matchStopTarget(key, prefix, channelID string, t *int) bool {
	streamID := strings.TrimPrefix(key, prefix)
	if t == nil {
		return trimStreamIDSuffix(streamID) == channelID
	}
	return streamID == PlayStreamID(channelID, *t)
}

// PlayStreamID 返回不同类型播放流在 ZLM 中的 StreamID。
// 实时预览保持通道 ID 不变（前端与 AI 分析依赖该约定）；
// 回放/下载追加类型后缀，与实时预览隔离，避免抢占同一 RTP 服务器。
func PlayStreamID(channelID string, t int) string {
	switch t {
	case 1:
		return channelID + playbackStreamSuffix
	case 2:
		return channelID + downloadStreamSuffix
	default:
		return channelID
	}
}

// 历史流类型后缀
const (
	playbackStreamSuffix = "_playback"
	downloadStreamSuffix = "_download"
)

// trimStreamIDSuffix 从 ZLM StreamID 还原真实通道 ID（仅剥离一层类型后缀）。
func trimStreamIDSuffix(streamID string) string {
	if s, ok := strings.CutSuffix(streamID, playbackStreamSuffix); ok {
		return s
	}
	if s, ok := strings.CutSuffix(streamID, downloadStreamSuffix); ok {
		return s
	}
	return streamID
}

// IsHistoricalStream 判断 ZLM StreamID 是否为 GB28181 历史流（录像回放/录像下载）。
//
// 这类流由 pkg/gbs 自行建立、录制与销毁（下载流落在 Recording.StorageDir/device-download，
// 回放流仅供拉流观看）。owl 平台侧的「本地录像」自动录制渠道（ZLM on_stream_changed 钩子）
// 必须跳过它们：否则会把设备下载/回放流误录进本地录像列表（两渠道混淆），还会与 gbs 的
// 下载录制争抢同一路流的 ZLM 录制，导致下载落错目录或录制失败。
func IsHistoricalStream(streamID string) bool {
	return strings.HasSuffix(streamID, playbackStreamSuffix) ||
		strings.HasSuffix(streamID, downloadStreamSuffix)
}

// StopPlay 加锁的停止播放
func (g *GB28181API) StopPlay(ctx context.Context, in *StopPlayInput) error {
	ch, ok := g.svr.memoryStorer.GetChannel(in.Channel.DeviceID, in.Channel.ChannelID)
	if !ok {
		return ErrDeviceNotExist
	}

	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()

	defer func() {
		// 只有停掉实时流时才清除通道的"播放中"标记
		if in.T == nil || *in.T == 0 {
			g.svr.gb.core.UpdatePlaying(ctx, in.Channel.DeviceID, in.Channel.ChannelID, false)
		}
		// 停掉下载流时标记任务 stopped（completed/failed 为终态，不会被覆盖）
		if in.T == nil || *in.T == 2 {
			g.markDownloadTask(in.Channel.DeviceID, in.Channel.ChannelID, DownloadStateStopped)
		}
	}()
	return g.stopPlay(ch, in)
}

// stopPlayStreamOnly 只清理指定类型的流（发 BYE + 删除 streams 条目），不触碰下载任务状态、
// 也不清除通道"播放中"标记。供下载两级回退重试时清理上一条残留流：既要精准停掉目标流
// （in.T 指定类型，避免 Play 的 T=nil 全量清理误伤实时预览），又不能把任务误标成 stopped。
func (g *GB28181API) stopPlayStreamOnly(in *StopPlayInput) error {
	ch, ok := g.svr.memoryStorer.GetChannel(in.Channel.DeviceID, in.Channel.ChannelID)
	if !ok {
		return ErrDeviceNotExist
	}
	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()
	return g.stopPlay(ch, in)
}

// SelectLiveStream 为通道选择实时码流，并让媒体服务器在下次拉流时重新发起 INVITE。
func (s *Server) SelectLiveStream(channel *ipc.Channel, subStream bool) error {
	dev, ok := s.memoryStorer.Load(channel.DeviceID)
	if !ok {
		if subStream {
			return ErrDeviceNotExist
		}
		return nil
	}
	dev.playMutex.Lock()
	defer dev.playMutex.Unlock()

	if dev.subStreams[channel.ChannelID] == subStream {
		return nil
	}
	ch, ok := dev.GetChannel(channel.ChannelID)
	if !ok {
		return ErrChannelNotExist
	}
	live := 0
	if err := s.gb.stopPlay(ch, &StopPlayInput{Channel: channel, T: &live}); err != nil {
		slog.Warn("切换实时码流时发送 BYE 失败", "channel_id", channel.ID, "err", err)
	}
	if subStream {
		if dev.subStreams == nil {
			dev.subStreams = make(map[string]bool)
		}
		dev.subStreams[channel.ChannelID] = true
	} else {
		delete(dev.subStreams, channel.ChannelID)
	}
	return nil
}

func (g *GB28181API) Play(in *PlayInput) error {
	if in.StreamMode == 2 && in.Context != nil && in.Context.Err() != nil {
		return in.Context.Err()
	}
	if in.T >= 1 && in.EndTime <= in.StartTime {
		return ErrRecordRangeInvalid
	}
	log := slog.With("deviceID", in.Channel.DeviceID, "channelID", in.Channel.ChannelID, "type", in.T)
	log.Info("开始播放流程")
	ch, ok := g.svr.memoryStorer.GetChannel(in.Channel.DeviceID, in.Channel.ChannelID)
	if !ok {
		log.Error("通道不存在")
		wsnotify.IPCWarn("通道不存在，请等待设备注册或心跳后再试", in.Channel.DeviceID, in.Channel.ChannelID)
		return ErrChannelNotExist
	}

	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()

	if !ch.device.IsOnline {
		return ErrDeviceOffline
	}

	// 播放中
	// 流 key 与 ZLM StreamID 都按类型区分：实时预览（T=0）用通道 ID 保持与既有前端/
	// AI 分析兼容；回放（T=1）/下载（T=2）加类型后缀，避免与实时预览抢占同一个
	// ZLM RTP 服务器（否则后发起者会收到 "This stream already exists"）。
	streamID := PlayStreamID(in.Channel.ID, in.T)
	key := "play:" + in.Channel.DeviceID + ":" + streamID

	// 并发守卫：前端一次"点开"可能建立多个播放器连接（ws-flv/rtsp/rtc），每个连接在流
	// 未就绪时都会触发 ZLM on_stream_not_found → gbadapter 异步调一次 Play。旧逻辑对已
	// 存在流"先停止再播放"，会把刚成功的协商杀掉（BYE + RTP 端口/SSRC 抖动）：2026-12-15
	// 真机回归中二楼大门 6 秒内收到 4 次 INVITE、每次都被 owl 自己的 BYE 拆掉，设备最终
	// 主动 BYE 放弃。改为尽量复用：
	//   - INVITE 进行中（未应答，SIP 事务窗口内）→ 复用，所有播放器等同一条流；
	//   - 已应答（Resp 非空）且媒体宽限期内（设备正在连接/起推）→ 复用；
	//   - 仅过期僵尸（长时间无应答、或宽限期后仍未收到流）才真正停掉重拉。
	if existing, ok := g.streams.Load(key); ok {
		if playReusable(existing, time.Now()) {
			log.Debug("PLAY 进行中，复用现有流不重拉", "stream_id", streamID)
			return nil
		}
		log.Debug("PLAY 已存在流且已过期，先停止再播放", "stream_id", streamID)
		t := in.T
		if err := g.stopPlay(ch, &StopPlayInput{
			Channel: in.Channel,
			T:       &t,
		}); err != nil {
			slog.Error("stop play failed", "err", err)
		}
	}
	stream, _ := g.streams.LoadOrStore(key, &Streams{})
	// 记录本次拉流发起时刻：并发守卫的"进行中/刚应答"判定依赖它
	stream.invitedAt = time.Now()

	// 提前分配 SSRC，用于 ZLM 端口绑定防串流
	// SSRC 首位为流类型：0=实时，1=历史（回放/下载同属历史流，GB28181）
	ssrcType := 0
	if in.T >= 1 {
		ssrcType = 1
	}
	ssrc := g.getSSRC(ssrcType)
	ssrcVal, _ := strconv.ParseUint(ssrc, 10, 64)
	stream.ssrc = ssrc
	stream.T = in.T
	if in.T == 1 {
		stream.S = time.Unix(in.StartTime, 0)
		stream.E = time.Unix(in.EndTime, 0)
		stream.playbackSpeed = 1
		stream.playbackMedia = in.SMS
	}
	// 记录国标设备/通道编码：streams key 里的 streamID 用的是 ipc 通道 ID（带类型后缀），
	// 无法反推出国标通道编码。下载任务以 国标DeviceID:国标ChannelID 为 key，handleBYE
	// 必须靠这里保存的编码才能把任务正确标记为 completed（否则会永远卡在 streaming）。
	stream.DeviceID = in.Channel.DeviceID
	stream.ChannelID = in.Channel.ChannelID

	log.Debug("1. 开启RTP服务器等待接收视频流", "ssrc", ssrc)
	// 开启RTP服务器等待接收视频流，传入 ssrc 让 ZLM 校验，防止其他设备往该端口推流。
	// 遇 "stream already exists" 冲突时带退避重试（ZLM 释放旧流需要时间）。
	resp, err := g.openRTPServerWithRetry(in, streamID, ssrcVal)
	if err != nil {
		log.Debug("1.1. 开启RTP服务器失败", "err", err)
		wsnotify.IPCWarn("RTP服务器开启失败: "+err.Error(), in.Channel.DeviceID, in.Channel.ChannelID)
		g.streams.Delete(key)
		return err
	}

	log.Debug("2. 发送SDP请求", "port", resp.Port)
	if err := g.sipPlayPush2(ch, in, resp.Port, stream); err != nil {
		log.Debug("2.1. 发送SDP请求失败", "err", err)
		wsnotify.IPCWarn("INVITE失败: "+err.Error(), in.Channel.DeviceID, in.Channel.ChannelID)
		// Failed negotiations must release the exact allocated RTP tuple;
		// a retry must not reuse a stale dialog or consume another port.
		g.streams.Delete(key)
		if stream.Resp != nil {
			bye := sip.NewRequestFromResponse(sip.MethodBYE, stream.Resp)
			bye.SetDestination(ch.Source())
			bye.SetConnection(ch.Conn())
			if _, e := g.svr.Request(bye); e != nil {
				log.Debug("INVITE失败后注销媒体会话", "err", e)
			}
		}
		if _, e := g.sms.CloseRTPServer(in.SMS, zlm.CloseRTPServerRequest{StreamID: streamID}); e != nil {
			log.Debug("INVITE失败后释放RTP端口", "err", e)
		}
		if in.T == 0 {
			g.svr.gb.core.UpdatePlaying(context.TODO(), in.Channel.DeviceID, in.Channel.ChannelID, false)
		}
		return err
	}

	// 仅实时预览将通道标记为"播放中"；回放/下载是独立历史流，不改变实时状态
	if in.T == 0 {
		g.svr.gb.core.UpdatePlaying(context.TODO(), in.Channel.DeviceID, in.Channel.ChannelID, true)
	}

	return nil
}

// openRTPServerWithRetry 开启 ZLM RTP 接收端口。遇到 "stream already exists"
// 冲突时先关闭旧端口再重试，最多 openRTPServerRetryAttempts 次，每次间隔
// openRTPServerRetryDelay，给 ZLM 留出清理时间。非冲突错误立即返回，避免无谓等待。
func (g *GB28181API) openRTPServerWithRetry(in *PlayInput, streamID string, ssrcVal uint64) (*zlm.OpenRTPServerResponse, error) {
	var lastErr error
	for attempt := 1; attempt <= openRTPServerRetryAttempts; attempt++ {
		resp, err := g.sms.OpenRTPServer(in.SMS, zlm.OpenRTPServerRequest{
			TCPMode:  in.StreamMode,
			StreamID: streamID,
			SSRC:     ssrcVal,
		})
		if err == nil {
			if attempt > 1 {
				slog.Info("成功重新打开RTP服务器", "stream_id", streamID, "port", resp.Port, "attempt", attempt)
			}
			return resp, nil
		}
		lastErr = err
		// 仅 "流已存在" 值得重试；其余错误（参数非法、ZLM 离线等）立即失败
		if !strings.Contains(err.Error(), "already exists") && !strings.Contains(err.Error(), "-300") {
			return nil, err
		}
		slog.Warn("RTP服务器已存在，关闭旧端口后重试", "stream_id", streamID, "attempt", attempt, "err", err)
		if _, cerr := g.sms.CloseRTPServer(in.SMS, zlm.CloseRTPServerRequest{StreamID: streamID}); cerr != nil {
			slog.Warn("关闭旧RTP服务器失败", "stream_id", streamID, "err", cerr)
		}
		if attempt < openRTPServerRetryAttempts {
			time.Sleep(openRTPServerRetryDelay)
		}
	}
	return nil, lastErr
}

// GetIP 判断输入字符串并返回对应的IP地址
// 输入可能是IPv4地址、域名、空值或其他非法值
func GetIP(input string) (string, error) {
	slog.Info("开始域名解析", "输入", input)
	// 处理空字符串情况
	if input == "" {
		slog.Error("输入为空字符串")
		return input, fmt.Errorf("输入为空")
	}

	// 去除前后空格
	input = strings.TrimSpace(input)

	// 首先尝试直接解析为IPv4地址
	if ip := net.ParseIP(input); ip != nil {
		// 检查是否是IPv4地址
		if ip.To4() != nil {
			return ip.String(), nil
		}
		// 如果是IPv6地址，记录错误
		slog.Error("不支持的IPv6地址", "输入", input)
		return input, fmt.Errorf("IPv6地址暂不支持")
	}

	// 尝试解析为域名
	ips, err := net.LookupIP(input)
	if err != nil {
		slog.Error("域名解析失败", "域名", input, "错误", err)
		return input, fmt.Errorf("无法解析域名: %w", err)
	}

	// 从解析结果中优先选择IPv4地址
	for _, ip := range ips {
		if ip.To4() != nil {
			return ip.To4().String(), nil
		}
	}

	// 如果没有IPv4地址，选择第一个IPv6地址（如果有）
	if len(ips) > 0 {
		slog.Warn("域名只解析到IPv6地址", "域名", input)
		return ips[0].String(), nil
	}

	slog.Error("域名没有解析到任何IP地址", "域名", input)
	return input, fmt.Errorf("域名没有解析到IP地址")
}

// buildPlaySDP 构造实时播放的 SDP 报文体。
// streamMode: 0=UDP, 1=TCP被动, 2=TCP主动。子码流使用三种厂商兼容的 SDP 属性。
// 为什么 deviceID 和 channelID 分开传: Origin Username 应填设备 ID（GB28181 规范），
// 而 Subject 等其他字段需要通道 ID，两者不可混用。
func buildPlaySDP(deviceID, channelID, ip string, port int, streamMode int8, ssrc string, subStream bool) []byte {
	protocol := "TCP/RTP/AVP"
	if streamMode == 0 {
		protocol = "RTP/AVP"
	}

	video := sdp.Media{
		Description: sdp.MediaDescription{
			Type:     "video",
			Port:     port,
			Formats:  []string{"96", "97", "98", "99"},
			Protocol: protocol,
		},
	}
	video.AddAttribute("recvonly")

	switch streamMode {
	case 1:
		video.AddAttribute("setup", "passive")
		video.AddAttribute("connection", "new")
	case 2:
		video.AddAttribute("setup", "active")
		video.AddAttribute("connection", "new")
	}
	video.AddAttribute("rtpmap", "96", "PS/90000")
	video.AddAttribute("rtpmap", "97", "MPEG4/90000")
	video.AddAttribute("rtpmap", "98", "H264/90000")
	video.AddAttribute("rtpmap", "99", "H265/90000")

	if subStream {
		video.AddAttribute("stream", "1")
		video.AddAttribute("streamnumber", "1")
		video.AddAttribute("streamprofile", "1")
	}

	msg := &sdp.Message{
		Version: 0,
		Origin: sdp.Origin{
			Username:    deviceID,
			NetworkType: "IN",
			AddressType: "IP4",
			Address:     ip,
		},
		Name: "Play",
		URI:  fmt.Sprintf("%s:0", channelID),
		Connection: sdp.ConnectionData{
			NetworkType: "IN",
			AddressType: "IP4",
			IP:          net.ParseIP(ip),
		},
		Timing: []sdp.Timing{{}},
		Medias: []sdp.Media{video},
		SSRC:   ssrc,
	}

	body := msg.Append(nil).AppendTo(nil)
	body = append(body, "f=v/////a/1/8/1\r\n"...)
	return body
}

// buildHistorySDP 构造录像回放/下载的 SDP 报文体（GB/T 28181-2011 10.2.4）。
// sessionName: "Playback"（回放）或 "Download"（文件下载）。
//
// 与实时 buildPlaySDP 的差异：
//  1. 会话名 s=Playback / s=Download
//  2. t= 行给出回放时段，取值为 Unix 秒——GB28181 对 RFC4566 的偏离
//     （RFC4566 的 t= 为 NTP 秒，即 1900 纪元；gosdp 的 Timing 按 NTP 输出），
//     因此 Timing 置空、由 insertTimingLine 手工插入正确的 t= 行
//  3. 不附加实时的 f= 字段：回放控制字段格式厂商各异，缺省最兼容；
//     倍速/暂停控制后续通过停止+按新时段重新 INVITE 实现
func buildHistorySDP(deviceID, channelID, ip string, port int, streamMode int8, ssrc string, start, end int64, sessionName string) []byte {
	protocol := "TCP/RTP/AVP"
	if streamMode == 0 {
		protocol = "RTP/AVP"
	}

	video := sdp.Media{
		Description: sdp.MediaDescription{
			Type:     "video",
			Port:     port,
			Formats:  []string{"96", "97", "98", "99"},
			Protocol: protocol,
		},
	}
	video.AddAttribute("recvonly")

	switch streamMode {
	case 1:
		video.AddAttribute("setup", "passive")
		video.AddAttribute("connection", "new")
	case 2:
		video.AddAttribute("setup", "active")
		video.AddAttribute("connection", "new")
	}
	video.AddAttribute("rtpmap", "96", "PS/90000")
	video.AddAttribute("rtpmap", "97", "MPEG4/90000")
	video.AddAttribute("rtpmap", "98", "H264/90000")
	video.AddAttribute("rtpmap", "99", "H265/90000")

	msg := &sdp.Message{
		Version: 0,
		Origin: sdp.Origin{
			Username:    deviceID,
			NetworkType: "IN",
			AddressType: "IP4",
			Address:     ip,
		},
		Name: sessionName,
		URI:  fmt.Sprintf("%s:0", channelID),
		Connection: sdp.ConnectionData{
			NetworkType: "IN",
			AddressType: "IP4",
			IP:          net.ParseIP(ip),
		},
		Timing: []sdp.Timing{}, // 编码期不输出 t= 行，下方手工插入 Unix 秒格式
		Medias: []sdp.Media{video},
		SSRC:   ssrc,
	}

	body := msg.Append(nil).AppendTo(nil)
	return insertTimingLine(body, start, end)
}

// insertTimingLine 在 SDP 首个 m= 行之前插入 GB28181 格式的 t= 行（Unix 秒）。
// gosdp 以 LF 分行，此处保持一致。
func insertTimingLine(body []byte, start, end int64) []byte {
	tLine := []byte(fmt.Sprintf("t=%d %d\n", start, end))
	if idx := bytes.Index(body, []byte("m=")); idx > 0 {
		out := make([]byte, 0, len(body)+len(tLine))
		out = append(out, body[:idx]...)
		out = append(out, tLine...)
		return append(out, body[idx:]...)
	}
	return append(body, tLine...)
}

// sipPlayPush2 向摄像机发送 INVITE 请求拉取实时流。
//
// 为何不复用 wrapRequest 而独立构造：
//   - INVITE 的 To/From/Contact/Subject/Via 组合有严格的 GB28181 约束，
//     TP-Link 等厂商对报文字段校验苛刻，独立构造可精确控制每个头部，
//     避免通用函数的默认值干扰设备解析。
//
// GB28181 关键约束：
//  1. SDP `y=`（SSRC）必须与 SIP Subject 头中的发送方 SSRC 一致，
//     否则设备无法将信令与 RTP 流绑定，导致不推流。
//  2. Subject 格式：`<channel_id>:<sender_ssrc>,<sip_server_id>:0`。
func (g *GB28181API) sipPlayPush2(ch *Channel, in *PlayInput, port int, stream *Streams) error {
	cfg := g.sipConfig()
	address := g.svr.addressFor(cfg)
	ipstr := in.SMS.GetSDPIP()
	ip4str, err := GetIP(ipstr)
	if err != nil {
		slog.Error("域名解析失败", "域名", ipstr, "错误", err)
		return err
	}
	slog.Info("域名解析成功", "原始域名", ipstr, "解析IP", ip4str)

	// SSRC 已在 Play 中提前分配并绑定到 ZLM 端口，此处直接使用
	ssrc := stream.ssrc

	var body []byte
	switch in.T {
	case 1:
		body = buildHistorySDP(in.Channel.DeviceID, ch.ChannelID, ip4str, port, in.StreamMode, ssrc, in.StartTime, in.EndTime, historySession(in.HistorySDPSession, "Playback"))
	case 2:
		body = buildHistorySDP(in.Channel.DeviceID, ch.ChannelID, ip4str, port, in.StreamMode, ssrc, in.StartTime, in.EndTime, historySession(in.HistorySDPSession, "Download"))
	default:
		body = buildPlaySDP(in.Channel.DeviceID, ch.ChannelID, ip4str, port, in.StreamMode, ssrc, ch.device.subStreams[ch.ChannelID])
	}
	slog.Debug("INVITE SDP", "ssrc", ssrc, "channelID", ch.ChannelID, "body", string(body))

	dev := ch.device
	conn := dev.conn
	source := dev.source

	transport := "UDP"
	if source != nil && source.Network() == "tcp" {
		transport = "TCP"
	}

	// Via Host 优先级: 配置 sip.host → conn.LocalAddr → fromAddress LAN IP
	viaHost := resolveHost(cfg.Host)
	if viaHost == "" && conn != nil {
		if host, _, err := net.SplitHostPort(conn.LocalAddr().String()); err == nil {
			viaHost = host
		}
	}
	if viaHost == "" {
		viaHost = address.URI.FHost
	}

	deviceHost := cfg.GetDomain()
	if source != nil {
		deviceHost = source.String()
	}
	toURI, _ := sip.ParseURI(fmt.Sprintf("sip:%s@%s", ch.ChannelID, deviceHost))
	toAddr := &sip.Address{URI: toURI, Params: sip.NewParams()}

	// Contact: 纯地址不带 DisplayName
	contact := &sip.Address{URI: address.URI, Params: sip.NewParams()}

	fromURI, _ := sip.ParseURI(fmt.Sprintf("sip:%s@%s", cfg.ID, cfg.GetDomain()))
	hb := sip.NewHeaderBuilder().
		SetMethod(sip.MethodInvite).
		SetTo(toAddr).
		SetContact(contact).
		AddVia(&sip.ViaHop{
			ProtocolName:    "SIP",
			ProtocolVersion: "2.0",
			Transport:       transport,
			Host:            viaHost,
			Params:          sip.NewParams().Add("branch", sip.String{Str: sip.GenerateBranch()}),
		}).
		SetFrom(&sip.Address{URI: fromURI, Params: sip.NewParams().Add("tag", sip.String{Str: sip.RandString(5)})}).
		SetContentType(&sip.ContentTypeSDP).
		SetSubject(fmt.Sprintf("%s:%s,%s:%s", ch.ChannelID, ssrc, cfg.ID, "0"))

	req := sip.NewRequest("", sip.MethodInvite, toAddr.URI, sip.DefaultSipVersion, hb.Build(), body)
	req.SetDestination(source)
	req.SetConnection(conn)

	slog.Debug("INVITE 完整报文", "request", req.String())

	tx, err := g.svr.Request(req)
	if err != nil {
		slog.Error("INVITE 发送失败", "channelID", ch.ChannelID, "ssrc", ssrc, "err", err)
		return err
	}
	// 回退到原始 INVITE 等待行为：sipResponse/GetResponse 单次发送、靠 SIP 事务 20s
	// idle timeout 兜底、不做应用层重传。此前引入的"1s 重传 + 10s 总预算"在部分 NVR
	// （如 gbr6res）上适得其反——设备对重复 INVITE 不应答、或应答慢于 10s，导致
	// context deadline exceeded、实时视频完全拉不起来。先恢复已知可用行为，重传策略
	// 待拿到设备侧抓包后再稳妥评估。
	resp, err := sipResponse(tx)
	if err != nil {
		slog.Error("INVITE 等待响应失败", "channelID", ch.ChannelID, "ssrc", ssrc, "err", err)
		return err
	}

	if contact, _ := resp.Contact(); contact == nil {
		resp.AppendHeader(&sip.ContactHeader{
			DisplayName: address.DisplayName,
			Address:     &sip.URI{FUser: sip.String{Str: cfg.ID}, FHost: cfg.GetDomain()},
			Params:      sip.NewParams(),
		})
	}

	if in.StreamMode == 2 && (source == nil || resp.Source() == nil || source.String() != resp.Source().String()) {
		return fmt.Errorf("TCP 主动收流响应来源与注册设备不一致")
	}
	stream.Resp = resp
	if call, ok := resp.CallID(); ok {
		stream.dialogID.Store(new(call.String()))
	}
	if c, ok := resp.CSeq(); ok {
		stream.CseqNo = c.SeqNo
	}

	ackReq := sip.NewRequestFromResponse(sip.MethodACK, resp)
	if err := tx.Request(ackReq); err != nil {
		return err
	}
	if in.StreamMode != 2 {
		return nil
	}
	// The passive peer starts its accept loop once it receives ACK. Its
	// listening socket was reserved before SDP 200; connect after ACK.
	host, mediaPort, err := activeRTPAnswer(string(resp.Body()), source)
	if err != nil {
		return err
	}
	parent := in.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 7*time.Second)
	defer cancel()
	return g.sms.ConnectRTPServer(ctx, in.SMS, PlayStreamID(in.Channel.ID, in.T), host, mediaPort)
}

// sip 请求播放
// func SipPlay(data *Streams) (*Streams, error) {
// 	channel := Channels{ChannelID: data.ChannelID}
// 	// if err := db.Get(db.DBClient, &channel); err != nil {
// 	// 	if db.RecordNotFound(err) {
// 	// 		return nil, errors.New("通道不存在")
// 	// 	}
// 	// 	return nil, err
// 	// }

// 	data.DeviceID = channel.DeviceID
// 	data.StreamType = channel.StreamType
// 	// 使用通道的播放模式进行处理
// 	switch channel.StreamType {
// 	case m.StreamTypePull:
// 		// 拉流

// 	default:
// 		// 推流模式要求设备在线且活跃
// 		if time.Now().Unix()-channel.Active > 30*60 || channel.Status != m.DeviceStatusON {
// 			return nil, errors.New("通道已离线")
// 		}
// 		user, ok := _activeDevices.Get(channel.DeviceID)
// 		if !ok {
// 			return nil, errors.New("设备已离线")
// 		}
// 		// GB28181推流
// 		if data.StreamID == "" {
// 			ssrcLock.Lock()
// 			// data.ssrc =g. getSSRC(data.T)
// 			data.StreamID = ssrc2stream(data.ssrc)

// 			// 成功后保存
// 			// db.Create(db.DBClient, data)
// 			ssrcLock.Unlock()
// 		}

// 		var err error
// 		data, err = sipPlayPush(data, channel, user)
// 		if err != nil {
// 			return nil, fmt.Errorf("获取视频失败:%v", err)
// 		}
// 	}

// 	data.HTTP = fmt.Sprintf("%s/rtp/%s/hls.m3u8", config.Media.HTTP, data.StreamID)
// 	data.RTMP = fmt.Sprintf("%s/rtp/%s", config.Media.RTMP, data.StreamID)
// 	data.RTSP = fmt.Sprintf("%s/rtp/%s", config.Media.RTSP, data.StreamID)
// 	data.WSFLV = fmt.Sprintf("%s/rtp/%s.live.flv", config.Media.WS, data.StreamID)

// 	data.Ext = time.Now().Unix() + 2*60 // 2分钟等待时间
// 	StreamList.Response.Store(data.StreamID, data)
// 	if data.T == 0 {
// 		StreamList.Succ.Store(data.ChannelID, data)
// 	}
// 	// db.Save(db.DBClient, data)
// 	return data, nil
// }

// func sipPlayPush(data *Streams, channel Channels, device Devices) (*Streams, error) {
// 	var (
// 		s sdp.Session
// 		b []byte
// 	)
// 	name := "Play"
// 	protocal := "TCP/RTP/AVP"
// 	if data.T == 1 {
// 		name = "Playback"
// 		protocal = "RTP/RTCP"
// 	}

// 	video := sdp.Media{
// 		Description: sdp.MediaDescription{
// 			Type:     "video",
// 			Port:     _sysinfo.MediaServerRtpPort,
// 			Formats:  []string{"96", "98", "97"},
// 			Protocol: protocal,
// 		},
// 	}
// 	video.AddAttribute("recvonly")
// 	if data.T == 0 {
// 		video.AddAttribute("setup", "passive")
// 		video.AddAttribute("connection", "new")
// 	}
// 	video.AddAttribute("rtpmap", "96", "PS/90000")
// 	video.AddAttribute("rtpmap", "98", "H264/90000")
// 	video.AddAttribute("rtpmap", "97", "MPEG4/90000")

// 	// defining message
// 	msg := &sdp.Message{
// 		Origin: sdp.Origin{
// 			Username: _serverDevices.DeviceID, // 媒体服务器id
// 			Address:  _sysinfo.MediaServerRtpIP.String(),
// 		},
// 		Name: name,
// 		Connection: sdp.ConnectionData{
// 			IP:  _sysinfo.MediaServerRtpIP,
// 			TTL: 0,
// 		},
// 		Timing: []sdp.Timing{
// 			{
// 				Start: data.S,
// 				End:   data.E,
// 			},
// 		},
// 		Medias: []sdp.Media{video},
// 		SSRC:   data.ssrc,
// 	}
// 	if data.T == 1 {
// 		msg.URI = fmt.Sprintf("%s:0", channel.ChannelID)
// 	}

// 	// appending message to session
// 	s = msg.Append(s)
// 	// appending session to byte buffer
// 	b = s.AppendTo(b)
// 	uri, _ := sip.ParseURI(channel.URIStr)
// 	channel.addr = &sip.Address{URI: uri}
// 	_serverDevices.addr.Params.Add("tag", sip.String{Str: sip.RandString(20)})
// 	hb := sip.NewHeaderBuilder().SetTo(channel.addr).SetFrom(_serverDevices.addr).AddVia(&sip.ViaHop{
// 		Params: sip.NewParams().Add("branch", sip.String{Str: sip.GenerateBranch()}),
// 	}).SetContentType(&sip.ContentTypeSDP).SetMethod(sip.MethodInvite).SetContact(_serverDevices.addr)
// 	req := sip.NewRequest("", sip.MethodInvite, channel.addr.URI, sip.DefaultSipVersion, hb.Build(), b)
// 	req.SetDestination(device.source)
// 	req.AppendHeader(&sip.GenericHeader{HeaderName: "Subject", Contents: fmt.Sprintf("%s:%s,%s:%s", channel.ChannelID, data.StreamID, _serverDevices.DeviceID, data.StreamID)})
// 	req.SetRecipient(channel.addr.URI)
// 	tx, err := svr.Request(req)
// 	if err != nil {
// 		// logrus.Warningln("sipPlayPush fail.id:", device.DeviceID, channel.ChannelID, "err:", err)
// 		return data, err
// 	}
// 	// response
// 	response, err := sipResponse(tx)
// 	if err != nil {
// 		// logrus.Warningln("sipPlayPush response fail.id:", device.DeviceID, channel.ChannelID, "err:", err)
// 		return data, err
// 	}
// 	data.Resp = response
// 	// ACK
// 	tx.Request(sip.NewRequestFromResponse(sip.MethodACK, response))

// 	callid, _ := response.CallID()
// 	data.CallID = string(*callid)

// 	cseq, _ := response.CSeq()
// 	if cseq != nil {
// 		data.CseqNo = cseq.SeqNo
// 	}

// 	// from, _ := response.From()
// 	// to, _ := response.To()
// 	// for k, v := range to.Params.Items() {
// 	// 	data.Ttag[k] = v.String()
// 	// }
// 	// for k, v := range from.Params.Items() {
// 	// 	data.Ftag[k] = v.String()
// 	// }
// 	data.Status = 0

// 	return data, err
// }

// // sip 停止播放
// func SipStopPlay(ssrc string) {
// 	zlmCloseStream(ssrc)
// 	data, ok := StreamList.Response.Load(ssrc)
// 	if !ok {
// 		return
// 	}
// 	play := data.(*Streams)
// 	if play.StreamType == m.StreamTypePush {
// 		// 推流，需要发送关闭请求
// 		resp := play.Resp
// 		u, ok := _activeDevices.Load(play.DeviceID)
// 		if !ok {
// 			return
// 		}
// 		user := u.(Devices)
// 		req := sip.NewRequestFromResponse(sip.MethodBYE, resp)
// 		req.SetDestination(user.source)
// 		tx, err := svr.Request(req)
// 		if err != nil {
// 			// logrus.Warningln("sipStopPlay bye fail.id:", play.DeviceID, play.ChannelID, "err:", err)
// 		}
// 		_, err = sipResponse(tx)
// 		if err != nil {
// 			// logrus.Warnln("sipStopPlay response fail", err)
// 			play.Msg = err.Error()
// 		} else {
// 			play.Status = 1
// 			play.Stop = true
// 		}
// 		// db.Save(db.DBClient, play)
// 	}
// 	StreamList.Response.Delete(ssrc)
// 	if play.T == 0 {
// 		StreamList.Succ.Delete(play.ChannelID)
// 	}
// }
