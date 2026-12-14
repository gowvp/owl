package gbs

import (
	"strings"
	"testing"

	"github.com/gowvp/owl/internal/core/ipc"
)

func TestBuildPlaybackSDP(t *testing.T) {
	const (
		devID = "34020000002000000001"
		chID  = "34020000002000020001"
		ssrc  = "1320000001" // 首位 1 = 历史流（GB28181）
	)
	body := string(buildHistorySDP(devID, chID, "192.168.1.100", 5060, 1, ssrc, 1765000000, 1765003600, "Playback"))

	// 1. 会话名 Playback
	if !strings.Contains(body, "s=Playback") {
		t.Fatalf("SDP 应包含 s=Playback：\n%s", body)
	}
	// 2. t= 行为 Unix 秒（GB28181 对 RFC4566 NTP 秒的偏离）
	if !strings.Contains(body, "t=1765000000 1765003600") {
		t.Fatalf("SDP 应包含 Unix 秒 t= 行：\n%s", body)
	}
	// 3. t= 行位于 m= 行之前（SDP 结构合法）
	tIdx := strings.Index(body, "t=1765000000")
	mIdx := strings.Index(body, "m=")
	if tIdx < 0 || mIdx < 0 || tIdx > mIdx {
		t.Fatalf("t= 行应位于 m= 行之前：\n%s", body)
	}
	// 4. SSRC 写入
	if !strings.Contains(body, ssrc) {
		t.Fatalf("SDP 应包含 SSRC %s：\n%s", ssrc, body)
	}
	// 5. 不携带实时的 f= 字段
	if strings.Contains(body, "f=v/////a/1/8/1") {
		t.Fatalf("回放 SDP 不应携带实时 f= 字段：\n%s", body)
	}
	// 6. TCP 被动模式的属性
	if !strings.Contains(body, "a=setup:passive") {
		t.Fatalf("streamMode=1 应包含 a=setup:passive：\n%s", body)
	}
	// 7. 收流地址与设备 ID
	if !strings.Contains(body, "192.168.1.100") || !strings.Contains(body, devID) {
		t.Fatalf("SDP 应包含收流 IP 与设备 ID：\n%s", body)
	}
}

func TestBuildDownloadSDP(t *testing.T) {
	const devID = "34020000002000000001"
	body := string(buildHistorySDP(devID, "34020000002000020001", "192.168.1.100", 5060, 0, "1320000001", 1765000000, 1765003600, "Download"))

	if !strings.Contains(body, "s=Download") {
		t.Fatalf("SDP 应包含 s=Download：\n%s", body)
	}
	if !strings.Contains(body, "t=1765000000 1765003600") {
		t.Fatalf("SDP 应包含 Unix 秒 t= 行：\n%s", body)
	}
	if strings.Contains(body, "f=v/////a/1/8/1") {
		t.Fatalf("下载 SDP 不应携带实时 f= 字段：\n%s", body)
	}
	// UDP 模式协议
	if !strings.Contains(body, "RTP/AVP") {
		t.Fatalf("streamMode=0 应使用 RTP/AVP：\n%s", body)
	}
}

// TestHistorySessionOverride 验证下载回退：T=2 下载链路可把 SDP 会话名覆盖成 Playback，
// 且生成的 SDP 依然合法（s=Playback + Unix 秒 t= 行）。用于不支持 Download 命令的设备。
func TestHistorySessionOverride(t *testing.T) {
	if got := historySession("", "Download"); got != "Download" {
		t.Fatalf("空覆盖应回退默认会话名，实际 %q", got)
	}
	if got := historySession("Playback", "Download"); got != "Playback" {
		t.Fatalf("非空覆盖应生效，实际 %q", got)
	}
	const devID = "34020000002000000001"
	body := string(buildHistorySDP(devID, "34020000002000020001", "192.168.1.100", 5060, 0,
		"1320000001", 1765000000, 1765003600, historySession("Playback", "Download")))
	if !strings.Contains(body, "s=Playback") {
		t.Fatalf("回退 SDP 会话名应为 Playback：\n%s", body)
	}
	if !strings.Contains(body, "t=1765000000 1765003600") {
		t.Fatalf("回退 SDP 应携带 Unix 秒 t= 时段：\n%s", body)
	}
}

func TestDownloadTaskLifecycle(t *testing.T) {
	api := &GB28181API{}
	const devID, chID = "dev1", "ch1"

	// 无任务时返回 nil
	if api.DownloadTask(devID, chID) != nil {
		t.Fatal("无任务时应返回 nil")
	}

	// 非法时间范围在触达设备流程之前即被拒绝
	if err := api.Download(&DownloadInput{
		Channel:   &ipc.Channel{DeviceID: devID, ChannelID: chID},
		StartTime: 100, EndTime: 50,
	}); err != ErrRecordRangeInvalid {
		t.Fatalf("非法时间范围应返回 ErrRecordRangeInvalid，实际: %v", err)
	}

	key := downloadTaskKey(devID, chID)

	// streaming → completed（设备 BYE）
	api.downloads.Store(key, &DownloadTask{DeviceID: devID, ChannelID: chID, State: DownloadStateStreaming})
	api.markDownloadTask(devID, chID, DownloadStateCompleted)
	if got := api.DownloadTask(devID, chID); got.State != DownloadStateCompleted {
		t.Fatalf("应为 completed，实际 %s", got.State)
	}

	// completed 为终态：不被后续 stopped 覆盖
	api.markDownloadTask(devID, chID, DownloadStateStopped)
	if got := api.DownloadTask(devID, chID); got.State != DownloadStateCompleted {
		t.Fatalf("completed 终态不应被 stopped 覆盖，实际 %s", got.State)
	}

	// streaming → stopped（主动停止）
	api.downloads.Store(key, &DownloadTask{DeviceID: devID, ChannelID: chID, State: DownloadStateStreaming})
	api.markDownloadTask(devID, chID, DownloadStateStopped)
	if got := api.DownloadTask(devID, chID); got.State != DownloadStateStopped {
		t.Fatalf("应为 stopped，实际 %s", got.State)
	}

	// failed 为终态：不被覆盖
	api.downloads.Store(key, &DownloadTask{DeviceID: devID, ChannelID: chID, State: DownloadStateFailed})
	api.markDownloadTask(devID, chID, DownloadStateCompleted)
	if got := api.DownloadTask(devID, chID); got.State != DownloadStateFailed {
		t.Fatalf("failed 终态不应被覆盖，实际 %s", got.State)
	}
}

func TestInsertTimingLine(t *testing.T) {
	// 常规：插入到首个 m= 行之前
	body := []byte("v=0\no=1 2 3 IN IP4 1.2.3.4\ns=Playback\nc=IN IP4 1.2.3.4\nm=video 5060 RTP/AVP 96\n")
	out := string(insertTimingLine(body, 100, 200))
	if !strings.Contains(out, "t=100 200\nm=video") {
		t.Fatalf("t= 行应紧邻 m= 行之前：\n%s", out)
	}
	// 无 m= 行：追加到末尾
	out = string(insertTimingLine([]byte("v=0\ns=Playback\n"), 1, 2))
	if !strings.HasSuffix(out, "t=1 2\n") {
		t.Fatalf("无 m= 行时 t= 应追加到末尾：\n%s", out)
	}
}

func TestPlayRangeValidation(t *testing.T) {
	// 非法时段在触达设备流程之前即被拒绝
	api := &GB28181API{}
	if err := api.Play(&PlayInput{T: 1, StartTime: 100, EndTime: 50}); err != ErrRecordRangeInvalid {
		t.Fatalf("T=1 且 EndTime<StartTime 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
	if err := api.Play(&PlayInput{T: 1, StartTime: 100, EndTime: 100}); err != ErrRecordRangeInvalid {
		t.Fatalf("T=1 且 EndTime==StartTime 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}

	// 实时播放（T=0）不受时段校验影响，走正常设备流程（fake store 无通道 → ErrChannelNotExist）
	apiWithStore := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	err := apiWithStore.Play(&PlayInput{
		T:       0,
		Channel: &ipc.Channel{DeviceID: "dev1", ChannelID: "ch1"},
	})
	if err == ErrRecordRangeInvalid {
		t.Fatal("实时播放不应触发时段校验")
	}
	if err != ErrChannelNotExist {
		t.Fatalf("fake store 无通道应返回 ErrChannelNotExist，实际: %v", err)
	}
}
