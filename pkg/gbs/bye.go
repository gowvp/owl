package gbs

import (
	"context"
	"log/slog"
	"strings"

	wsnotify "github.com/gowvp/owl/internal/notify"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/gowvp/owl/pkg/zlm"

	sms "github.com/gowvp/owl/internal/core/sms"
)

// handleBYE 处理摄像头主动发起的 BYE 请求。
// 摄像头在 INVITE 建立媒体会话后，若 RTP 连接失败或内部异常，
// 会主动发送 BYE 终止会话。系统需据此清理 RTP 资源和播放状态。
func (g *GB28181API) handleBYE(ctx *sip.Context) {
	callID, ok := ctx.Request.CallID()
	if !ok {
		ctx.Log.Warn("BYE 缺少 CallID")
		ctx.String(400, "Bad Request")
		return
	}
	callIDStr := callID.String()
	ctx.Log.Debug("收到设备 BYE", "call_id", callIDStr, "from", ctx.Source)

	// 先回 200 OK，再同步清理（handler 已在独立 goroutine 中运行）
	ctx.String(200, "OK")

	var foundKey string
	var foundStream *Streams
	g.streams.Range(func(key string, stream *Streams) bool {
		if dialog := stream.dialogID.Load(); dialog != nil && *dialog == callIDStr {
			foundKey = key
			foundStream = stream
			return false
		}
		return true
	})

	if foundKey == "" {
		ctx.Log.Debug("BYE 未匹配到活跃会话", "call_id", callIDStr)
		return
	}

	foundStream.ended.Store(true)
	// Serialize cleanup with an in-flight INFO or new INVITE. A delayed BYE
	// must not close a replacement which reuses the same stream name.
	if ch, ok := g.svr.memoryStorer.GetChannel(foundStream.DeviceID, foundStream.ChannelID); ok {
		ch.device.playMutex.Lock()
		defer ch.device.playMutex.Unlock()
	}
	if !g.streams.CompareAndDelete(foundKey, foundStream) {
		return
	}
	ctx.Log.Debug("BYE 已清理 streams 条目", "key", foundKey)

	// key 格式: "play:deviceID:channelID"
	parts := strings.SplitN(foundKey, ":", 3)
	if len(parts) != 3 {
		return
	}

	deviceID, streamID := parts[1], parts[2]
	// streams key 里的 streamID 编码的是 ipc 通道 ID（带类型后缀），无法反推国标编码；
	// 而下载任务与「播放中」标记都以 国标DeviceID:国标ChannelID 为键（UpdatePlaying 也按
	// deviceID+国标channelID 查通道）。优先用 Play 时记录在流上的国标编码，缺失时退回
	// 剥离后缀的旧行为仅作兜底。此前用 ipc ID 会导致：下载任务永远卡 streaming、
	// 实时流 BYE 后 IsPlaying 清不掉。
	if foundStream != nil && foundStream.DeviceID != "" {
		deviceID = foundStream.DeviceID
	}
	gbChannelID := trimStreamIDSuffix(streamID)
	if foundStream != nil && foundStream.ChannelID != "" {
		gbChannelID = foundStream.ChannelID
	}

	// 下载流被设备结束：先校验归档文件再决定 completed/failed。ZLM 是流关闭后才异步封口
	// mp4，不能一收到 BYE 就直接报 completed（会出现在「假 completed、实际无文件」）。
	if foundStream != nil && foundStream.T == 2 {
		g.verifyAndCompleteDownload(deviceID, gbChannelID, streamID)
	}
	ctx.Log.Warn("设备主动 BYE，终止推流", "device_id", deviceID, "channel_id", gbChannelID, "stream_id", streamID, "call_id", callIDStr)
	// 只有实时流才清除通道"播放中"标记
	if foundStream == nil || foundStream.T == 0 {
		g.svr.gb.core.UpdatePlaying(context.TODO(), deviceID, gbChannelID, false)
		wsnotify.IPCWarn("设备主动终止推流(BYE)", deviceID, gbChannelID)
	}

	svr := foundStream.playbackMedia
	var err error
	if svr == nil {
		svr, err = g.svr.mediaService.GetMediaServer(context.Background(), sms.DefaultMediaServerID)
	}
	if err != nil {
		slog.Warn("BYE closeRTP: 获取流媒体服务器失败", "err", err)
		return
	}
	// 关闭对应 streamID 的 RTP 服务器（实时预览即通道 ID，历史流带后缀）
	if _, err := g.sms.CloseRTPServer(svr, zlm.CloseRTPServerRequest{StreamID: streamID}); err != nil {
		slog.Warn("BYE closeRTP: 关闭失败", "stream_id", streamID, "err", err)
	}
}
