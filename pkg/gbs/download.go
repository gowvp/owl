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
	DownloadStateStreaming = "streaming" // INVITE 已建立，录制进行中
	DownloadStateCompleted = "completed" // 设备 BYE 结束，ZLM 归档文件
	DownloadStateStopped   = "stopped"   // 平台主动停止
	DownloadStateFailed    = "failed"    // INVITE 或启动录制失败
)

// DownloadTask 设备录像下载任务（内存态，进程重启即清空）
type DownloadTask struct {
	DeviceID  string `json:"device_id"`
	ChannelID string `json:"channel_id"`
	StartTime int64  `json:"start_time"` // 录像起始时间，Unix 秒
	EndTime   int64  `json:"end_time"`   // 录像结束时间，Unix 秒
	State     string `json:"state"`
	// FileDir 归档子目录名（位于 Recording.StorageDir 下）
	FileDir   string `json:"file_dir"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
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
func (g *GB28181API) Download(in *DownloadInput) error {
	if in.EndTime <= in.StartTime {
		return ErrRecordRangeInvalid
	}
	key := downloadTaskKey(in.Channel.DeviceID, in.Channel.ChannelID)

	// 清理旧任务（若有）：新下载会先停掉旧流，旧任务标记为 stopped
	g.markDownloadTask(in.Channel.DeviceID, in.Channel.ChannelID, DownloadStateStopped)

	// 复用播放流程建立流（T=2 → SDP s=Download）
	if err := g.Play(&PlayInput{
		Channel:    in.Channel,
		SMS:        in.SMS,
		StreamMode: in.StreamMode,
		T:          2,
		StartTime:  in.StartTime,
		EndTime:    in.EndTime,
	}); err != nil {
		g.downloads.Store(key, &DownloadTask{
			DeviceID:  in.Channel.DeviceID,
			ChannelID: in.Channel.ChannelID,
			StartTime: in.StartTime,
			EndTime:   in.EndTime,
			State:     DownloadStateFailed,
			CreatedAt: time.Now().Unix(),
			UpdatedAt: time.Now().Unix(),
		})
		return err
	}

	// 启动下载流录制。
	// INVITE 刚返回 200 OK 时设备尚未开始推送 RTP，ZLM 侧流还不存在，
	// 直接 startRecord 会被拒绝（can not find the stream）。这里带重试等待流建立。
	if err := g.startRecordWithRetry(in); err != nil {
		slog.Warn("download: 启动录制失败，停止流", "err", err)
		downloadT := 2
		_ = g.StopPlay(context.TODO(), &StopPlayInput{Channel: in.Channel, T: &downloadT})
		g.downloads.Store(key, &DownloadTask{
			DeviceID:  in.Channel.DeviceID,
			ChannelID: in.Channel.ChannelID,
			StartTime: in.StartTime,
			EndTime:   in.EndTime,
			State:     DownloadStateFailed,
			CreatedAt: time.Now().Unix(),
			UpdatedAt: time.Now().Unix(),
		})
		return err
	}

	now := time.Now().Unix()
	g.downloads.Store(key, &DownloadTask{
		DeviceID:  in.Channel.DeviceID,
		ChannelID: in.Channel.ChannelID,
		StartTime: in.StartTime,
		EndTime:   in.EndTime,
		State:     DownloadStateStreaming,
		FileDir:   downloadSubDir,
		CreatedAt: now,
		UpdatedAt: now,
	})
	slog.Info("download: 下载任务已启动",
		"device_id", in.Channel.DeviceID, "channel_id", in.Channel.ChannelID,
		"start", in.StartTime, "end", in.EndTime)
	return nil
}

// markDownloadTask 标记下载任务的终止状态。
// completed/failed 为终态，不被后续停止覆盖；copy-on-write 避免并发读写竞争。
func (g *GB28181API) markDownloadTask(deviceID, channelID, state string) {
	key := downloadTaskKey(deviceID, channelID)
	v, ok := g.downloads.Load(key)
	if !ok {
		return
	}
	task := v.(*DownloadTask)
	if task.State == DownloadStateCompleted || task.State == DownloadStateFailed {
		return
	}
	if task.State == state {
		return
	}
	next := *task
	next.State = state
	next.UpdatedAt = time.Now().Unix()
	g.downloads.Store(key, &next)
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
