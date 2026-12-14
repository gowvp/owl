package gbs

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/pkg/zlm"
)

// 下载任务状态
const (
	DownloadStateStarting  = "starting"  // 已受理，INVITE/录制启动中（异步建立）
	DownloadStateStreaming = "streaming" // INVITE 已建立且录制已启动，设备推流中
	DownloadStateCompleted = "completed" // 设备 BYE 结束且已校验到非空归档文件
	DownloadStateStopped   = "stopped"   // 平台主动停止
	DownloadStateFailed    = "failed"    // INVITE/录制失败、看门狗超时或完成校验失败
)

// 下载任务超时与看门狗参数。
// GB28181 下载是「尽速推流」（文件传输而非实时），正常远快于实时时长；
// 这里给出充足冗余，主要用于兜住「设备不 BYE / BYE 丢失 / 录制未建立」导致的永久滞留。
const (
	// downloadSetupTimeout starting 状态最长停留时间。INVITE(≤10s)+录制启动(≤20s) 正常应在
	// 30s 内完成，超过即视为异常，看门狗标记 failed 并清理流。
	downloadSetupTimeout = 60 * time.Second
	// downloadStreamMaxTimeout streaming 状态最长停留时间（下载墙钟上限）。
	downloadStreamMaxTimeout = 2 * time.Hour
	// downloadWatchInterval 看门狗扫描周期。
	downloadWatchInterval = 30 * time.Second
	// downloadVerifyAttempts / downloadVerifyInterval 设备 BYE 后校验归档文件的轮询次数与间隔。
	// ZLM 在流关闭后才异步封口 mp4，需给其留出落盘时间。
	downloadVerifyAttempts = 10
	downloadVerifyInterval = 1 * time.Second
)

// DownloadTask 设备录像下载任务（内存态，进程重启即清空）。
// 持久化/重启恢复见 P4 规划；当前为内存态 + 看门狗兜底。
type DownloadTask struct {
	DeviceID  string `json:"device_id"`
	ChannelID string `json:"channel_id"`
	StartTime int64  `json:"start_time"` // 录像起始时间，Unix 秒
	EndTime   int64  `json:"end_time"`   // 录像结束时间，Unix 秒
	State     string `json:"state"`
	// Message 失败/停止原因，便于调用方轮询时定位问题
	Message string `json:"message,omitempty"`
	// FileDir 归档子目录名（位于 Recording.StorageDir 下）
	FileDir   string `json:"file_dir"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// channelUID 内部字段：ipc.Channel.ID（ZLM streamID 的构成部分）。
	// 看门狗清理需要它来重建 StopPlayInput（streams key 按 ipc ID 组织）。
	channelUID string `json:"-"`
}

// DownloadInput 下载请求参数
type DownloadInput struct {
	Channel    *ipc.Channel
	SMS        *sms.MediaServer
	StreamMode int8
	StartTime  int64 // 录像起始时间，Unix 秒
	EndTime    int64 // 录像结束时间，Unix 秒
}

func downloadTaskKey(deviceID, channelID string) string {
	return deviceID + ":" + channelID
}

// Download 发起设备录像下载：
// 复用实时播放链路建立流（T=2 → SDP s=Download，SSRC 类型 1=历史流），
// INVITE 成功后对 ZLM 启动 mp4 录制；设备尽速推文件，BYE 结束后
// handleBYE 标记任务 completed，ZLM 随即归档文件到录制目录。
// 停止复用 StopPlay（同一 streams key，BYE 逻辑通用）。
// Download 发起设备录像下载（GB28181）。
//
// 采用「异步受理」：参数校验通过后立即建一个 starting 任务并返回，建立 INVITE 流与
// 启动录制放到后台 goroutine（runDownloadSetup）。这样 POST /channels/:id/download
// 不再同步阻塞最长 ~30s（INVITE 重传 + 录制启动重试），调用方通过 GET /channels/:id/download
// 轮询任务状态即可。参数级错误（时段非法）仍同步返回。
func (g *GB28181API) Download(in *DownloadInput) error {
	if in.EndTime <= in.StartTime {
		return ErrRecordRangeInvalid
	}

	// 清理旧任务（若有）：新下载会先停掉旧流，旧任务标记为 stopped
	g.markDownloadTask(in.Channel.DeviceID, in.Channel.ChannelID, DownloadStateStopped)

	key := downloadTaskKey(in.Channel.DeviceID, in.Channel.ChannelID)
	now := time.Now().Unix()
	g.downloads.Store(key, &DownloadTask{
		DeviceID:   in.Channel.DeviceID,
		ChannelID:  in.Channel.ChannelID,
		StartTime:  in.StartTime,
		EndTime:    in.EndTime,
		State:      DownloadStateStarting,
		FileDir:    downloadSubDir,
		CreatedAt:  now,
		UpdatedAt:  now,
		channelUID: in.Channel.ID,
	})

	go g.runDownloadSetup(in, key)
	return nil
}

// runDownloadSetup 后台建立下载流并启动录制，按结果推进任务状态。
//
// 两级尝试：先按标准 Download SDP；不少设备不支持 Download 命令（收 INVITE 回 200
// 却从不推流），此时自动回退用 Playback SDP 再试一次——仍走 T=2 下载链路（流 ID /
// 归档目录 / 任务标记都不变），只把 SDP 会话名换成 Playback 诱使设备推流录制。
// 两种都失败才标 failed。Download 能力正常的设备第一次即成功，行为与旧版一致。
func (g *GB28181API) runDownloadSetup(in *DownloadInput, key string) {
	attempts := []struct {
		session string
		note    string
	}{
		{"Download", ""},
		{"Playback", "设备不支持 Download，已回退为回放方式录制"},
	}
	var lastErr string
	for _, a := range attempts {
		ok, err := g.tryDownloadStream(in, a.session)
		if ok {
			g.markDownloadTaskMsg(in.Channel.DeviceID, in.Channel.ChannelID, DownloadStateStreaming, a.note)
			slog.Info("download: 下载任务已启动",
				"device_id", in.Channel.DeviceID, "channel_id", in.Channel.ChannelID,
				"sdp_session", a.session, "start", in.StartTime, "end", in.EndTime, "key", key)
			return
		}
		lastErr = err
		slog.Warn("download: 该 SDP 方式未能建立可录制的流，尝试下一种", "sdp_session", a.session, "err", err)
	}
	g.markDownloadTaskMsg(in.Channel.DeviceID, in.Channel.ChannelID, DownloadStateFailed, "未能建立录像流: "+lastErr)
	// 全部失败：尽力清理可能残留的下载流（先标 failed，随后 StopPlay 的 stopped 不会覆盖终态）
	g.cleanupDownloadStream(&DownloadTask{
		DeviceID:   in.Channel.DeviceID,
		ChannelID:  in.Channel.ChannelID,
		channelUID: in.Channel.ID,
	})
}

// tryDownloadStream 以指定 SDP 会话名建立下载流并启动录制。成功返回 true；失败会停掉
// 已建立的流并返回原因，供调用方换另一种 SDP 会话名重试。
func (g *GB28181API) tryDownloadStream(in *DownloadInput, session string) (bool, string) {
	if err := g.Play(&PlayInput{
		Channel:           in.Channel,
		SMS:               in.SMS,
		StreamMode:        in.StreamMode,
		T:                 2,
		StartTime:         in.StartTime,
		EndTime:           in.EndTime,
		HistorySDPSession: session,
	}); err != nil {
		return false, "建立流失败: " + err.Error()
	}
	// INVITE 200 OK 后设备才开始推 RTP，ZLM 需先收到首包才注册流，startRecord 带重试等待。
	if err := g.startRecordWithRetry(in); err != nil {
		// 精准清理这条残留流：只停 T=2 下载流（stopPlayStreamOnly），既不误伤实时预览，
		// 也不像公共 StopPlay 那样把任务标成 stopped——回退重试中的中间态不应让客户端误以为已被停止。
		downloadT := 2
		_ = g.stopPlayStreamOnly(&StopPlayInput{Channel: in.Channel, T: &downloadT})
		return false, "启动录制失败: " + err.Error()
	}
	return true, ""
}

// markDownloadTask 标记下载任务状态（不带原因）。
// completed/failed 为终态，不被后续状态覆盖；copy-on-write 避免并发读写竞争。
func (g *GB28181API) markDownloadTask(deviceID, channelID, state string) {
	g.markDownloadTaskMsg(deviceID, channelID, state, "")
}

// markDownloadTaskMsg 以 copy-on-write 更新任务状态与原因。
// completed/failed 为终态，不被后续状态覆盖（避免已完成的下载被 stop/超时误改）。
func (g *GB28181API) markDownloadTaskMsg(deviceID, channelID, state, message string) {
	key := downloadTaskKey(deviceID, channelID)
	v, ok := g.downloads.Load(key)
	if !ok {
		return
	}
	task := v.(*DownloadTask)
	if task.State == DownloadStateCompleted || task.State == DownloadStateFailed {
		return
	}
	if task.State == state && message == "" {
		return
	}
	next := *task
	next.State = state
	if message != "" {
		next.Message = message
	}
	next.UpdatedAt = time.Now().Unix()
	g.downloads.Store(key, &next)
}

// verifyAndCompleteDownload 设备 BYE 结束后校验下载是否真产出了归档文件。
//
// ZLM 在流关闭后才异步封口 mp4，立即查目录可能为空，故延迟轮询 downloadVerifyAttempts 次；
// 确认存在非空文件才标 completed，否则标 failed——杜绝「设备一 BYE 就报 completed、
// 实际一个文件都没有」的假成功。streamID 为下载流的 ZLM StreamID（{ipcID}_download），
// 归档目录即以其命名，与 ListDownloadFiles/录制路径一致。
func (g *GB28181API) verifyAndCompleteDownload(deviceID, channelID, streamID string) {
	go func() {
		for attempt := 1; attempt <= downloadVerifyAttempts; attempt++ {
			files, err := g.ListDownloadFiles(streamID)
			if err == nil {
				var total int64
				for _, f := range files {
					total += f.Size
				}
				if total > 0 {
					g.markDownloadTask(deviceID, channelID, DownloadStateCompleted)
					slog.Info("download: 校验到归档文件，标记 completed",
						"device_id", deviceID, "channel_id", channelID,
						"files", len(files), "bytes", total, "stream", streamID)
					return
				}
			}
			time.Sleep(downloadVerifyInterval)
		}
		slog.Warn("download: 未校验到归档文件，标记 failed",
			"device_id", deviceID, "channel_id", channelID, "stream", streamID)
		g.markDownloadTaskMsg(deviceID, channelID, DownloadStateFailed, "设备已结束推送，但未产出可下载的录像文件")
	}()
}

// startDownloadWatchdog 启动下载任务看门狗：周期扫描，把卡在 starting/streaming 超过
// 上限的任务标记 failed 并尽力清理流，避免任务永久滞留、RTP 端口长期被占用。
// 由 NewServer 在进程生命周期内启动一次。
func (g *GB28181API) startDownloadWatchdog(ctx context.Context) {
	ticker := time.NewTicker(downloadWatchInterval)
	defer ticker.Stop()
	slog.Info("download watchdog started", "interval", downloadWatchInterval.String(),
		"setup_timeout", downloadSetupTimeout.String(), "stream_timeout", downloadStreamMaxTimeout.String())
	for {
		select {
		case <-ctx.Done():
			slog.Info("download watchdog stopped")
			return
		case <-ticker.C:
			g.scanDownloadTasks()
		}
	}
}

// scanDownloadTasks 扫描所有下载任务，对超时的 starting/streaming 任务做失败处理 + 清理。
func (g *GB28181API) scanDownloadTasks() {
	now := time.Now().Unix()
	g.downloads.Range(func(_, v any) bool {
		task, ok := v.(*DownloadTask)
		if !ok {
			return true
		}
		switch task.State {
		case DownloadStateStarting:
			if now-task.UpdatedAt > int64(downloadSetupTimeout.Seconds()) {
				slog.Warn("download watchdog: starting 超时，标记 failed 并清理",
					"device_id", task.DeviceID, "channel_id", task.ChannelID)
				g.markDownloadTaskMsg(task.DeviceID, task.ChannelID, DownloadStateFailed, "启动超时：设备未响应或录制未建立")
				g.cleanupDownloadStream(task)
			}
		case DownloadStateStreaming:
			if now-task.UpdatedAt > int64(downloadStreamMaxTimeout.Seconds()) {
				slog.Warn("download watchdog: streaming 超时，标记 failed 并清理",
					"device_id", task.DeviceID, "channel_id", task.ChannelID)
				g.markDownloadTaskMsg(task.DeviceID, task.ChannelID, DownloadStateFailed, "下载超时：设备长时间未结束推送")
				g.cleanupDownloadStream(task)
			} else if g.isDownloadStreamGone(task) {
				// 设备已推完、下载流已从 ZLM 注销，但没等到设备 BYE（不少 NVR 推完文件只停
				// RTP、不发 BYE）。此时 mp4 通常已归档，转入完成校验：校验到非空文件即
				// completed，否则 failed。避免任务干等 BYE / 2h 超时一直停在 streaming。
				// 校验 goroutine ≤ downloadVerifyAttempts×interval，远小于看门狗周期，不会被重复触发。
				slog.Info("download watchdog: 下载流已结束（未收到 BYE），转入完成校验",
					"device_id", task.DeviceID, "channel_id", task.ChannelID)
				g.verifyAndCompleteDownload(task.DeviceID, task.ChannelID, PlayStreamID(task.channelUID, 2))
			}
		}
		return true
	})
}

// isDownloadStreamGone 判断下载流是否已从 ZLM 注销（设备推完流停发 RTP，无论是否发 BYE）。
// 媒体服务不可用或查询出错时返回 false——宁可等下一轮，也不把"查不到"误判为"已结束"。
func (g *GB28181API) isDownloadStreamGone(task *DownloadTask) bool {
	if task.channelUID == "" || g.svr == nil || g.sms == nil {
		return false
	}
	svr, err := g.svr.mediaService.GetMediaServer(context.Background(), sms.DefaultMediaServerID)
	if err != nil || svr == nil {
		return false
	}
	items, err := g.sms.GetMediaInfo(svr, "rtp", PlayStreamID(task.channelUID, 2))
	if err != nil {
		return false
	}
	return len(items) == 0
}

// cleanupDownloadStream 尽力停止下载残留流（发 BYE + 清理 streams 条目）。
// 设备已离线时 StopPlay 会返回 ErrDeviceNotExist，属预期，ZLM RTP 端口会自行回收。
func (g *GB28181API) cleanupDownloadStream(task *DownloadTask) {
	two := 2
	in := &StopPlayInput{
		Channel: &ipc.Channel{ID: task.channelUID, DeviceID: task.DeviceID, ChannelID: task.ChannelID},
		T:       &two,
	}
	if err := g.StopPlay(context.TODO(), in); err != nil {
		slog.Debug("download watchdog: 清理流失败（设备可能已离线）",
			"device_id", task.DeviceID, "channel_id", task.ChannelID, "err", err)
	}
}

// DownloadTask 返回通道的下载任务，不存在时返回 nil
func (g *GB28181API) DownloadTask(deviceID, channelID string) *DownloadTask {
	v, ok := g.downloads.Load(downloadTaskKey(deviceID, channelID))
	if !ok {
		return nil
	}
	return v.(*DownloadTask)
}

// startRecordAttempts 启动录制的重试次数与间隔。
// INVITE 200 OK 后设备才开始推 RTP，ZLM 需先收到首包才注册流，
// 因此 startRecord 必须重试而非一次性调用。
//
// 重试窗口取 20 秒：设备（尤其与实时预览/AI 拉流并发时）推流首包可能明显延迟，
// 12×500ms=6s 在并发场景下会过早放弃。
const (
	startRecordAttempts = 40
	startRecordInterval = 500 * time.Millisecond
)

// downloadSubDir 下载录像在录制根目录下的子目录名。
// 使用 owl 统一的 Recording.StorageDir 作根，保证文件落在挂载卷内
// （容器部署时 StorageDir 指向挂载目录，容器重建不会丢文件）。
const downloadSubDir = "device-download"

// downloadRecordPath 返回下载录像的存储根路径（相对 ZLM 工作目录或绝对路径）。
// ZLM 会把 customized_path 作为目录前缀，在其下生成 {app}/{stream}/{date}/xxx.mp4。
func (g *GB28181API) downloadRecordPath() string {
	base := ""
	if g.cfg != nil {
		base = g.cfg.Server.Recording.StorageDir
	}
	if base == "" {
		base = "./configs/recordings"
	}
	return base + "/" + downloadSubDir
}

// startRecordWithRetry 等待 ZLM 流建立后启动 mp4 录制。
// 仅对"流不存在"重试，其他错误（参数非法等）立即返回，避免无意义等待。
func (g *GB28181API) startRecordWithRetry(in *DownloadInput) error {
	req := zlm.StartRecordRequest{
		Type:       1,                  // mp4
		Vhost:      "__defaultVhost__", // ZLM 要求必填，空值会被 300 参数缺失拒绝
		App:        "rtp",
		Stream:     PlayStreamID(in.Channel.ID, 2),
		CustomPath: g.downloadRecordPath(),
	}
	var lastErr error
	for i := range startRecordAttempts {
		if _, err := g.sms.StartRecord(in.SMS, req); err == nil {
			slog.Info("download: 录制已启动", "stream", in.Channel.ID, "attempt", i+1, "path", req.CustomPath)
			return nil
		} else {
			lastErr = err
			// 仅"流不存在"值得重试；其余错误立即失败
			if !strings.Contains(err.Error(), "can not find the stream") {
				return err
			}
		}
		time.Sleep(startRecordInterval)
	}
	return lastErr
}
