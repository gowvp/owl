package gbs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMarkDownloadTaskTerminalProtection 验证下载任务状态机的终态保护与推进：
// completed/failed 为终态不被覆盖；starting→streaming→failed 正常推进且带原因。
func TestMarkDownloadTaskTerminalProtection(t *testing.T) {
	api := &GB28181API{}

	// completed 终态：stopped / failed 都不得覆盖
	api.downloads.Store("d:c", &DownloadTask{DeviceID: "d", ChannelID: "c", State: DownloadStateCompleted})
	api.markDownloadTask("d", "c", DownloadStateStopped)
	if task := api.DownloadTask("d", "c"); task.State != DownloadStateCompleted {
		t.Fatalf("completed 终态不应被 stopped 覆盖，实际 %s", task.State)
	}
	api.markDownloadTaskMsg("d", "c", DownloadStateFailed, "x")
	if task := api.DownloadTask("d", "c"); task.State != DownloadStateCompleted {
		t.Fatalf("completed 终态不应被 failed 覆盖，实际 %s", task.State)
	}

	// starting → streaming 正常推进
	api.downloads.Store("d:c2", &DownloadTask{DeviceID: "d", ChannelID: "c2", State: DownloadStateStarting})
	api.markDownloadTaskMsg("d", "c2", DownloadStateStreaming, "")
	if task := api.DownloadTask("d", "c2"); task.State != DownloadStateStreaming {
		t.Fatalf("starting 应能推进到 streaming，实际 %s", task.State)
	}
	// streaming → failed 并记录原因
	api.markDownloadTaskMsg("d", "c2", DownloadStateFailed, "boom")
	task := api.DownloadTask("d", "c2")
	if task.State != DownloadStateFailed || task.Message != "boom" {
		t.Fatalf("streaming 应能标 failed 且带 message，实际 %+v", task)
	}
}

// TestScanDownloadTasksWatchdog 验证看门狗只清理超时的 starting/streaming 任务，
// 未超时的 streaming 任务不受影响。清理路径走 StopPlay（fakeMemoryStorer 返回不存在，
// 触发 ErrDeviceNotExist 提前返回，不触碰设备）。
func TestScanDownloadTasksWatchdog(t *testing.T) {
	api := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	now := time.Now().Unix()

	// ch1: starting 已超时 → 应被标 failed
	api.downloads.Store("dev1:ch1", &DownloadTask{
		DeviceID: "dev1", ChannelID: "ch1", State: DownloadStateStarting,
		UpdatedAt: now - int64(downloadSetupTimeout.Seconds()) - 10,
	})
	// ch2: streaming 未超时 → 保持不动
	api.downloads.Store("dev1:ch2", &DownloadTask{
		DeviceID: "dev1", ChannelID: "ch2", State: DownloadStateStreaming, UpdatedAt: now - 10,
	})
	// ch3: streaming 已超时 → 应被标 failed
	api.downloads.Store("dev1:ch3", &DownloadTask{
		DeviceID: "dev1", ChannelID: "ch3", State: DownloadStateStreaming,
		UpdatedAt: now - int64(downloadStreamMaxTimeout.Seconds()) - 10,
	})
	// ch4: 已是 completed 终态 → 看门狗不得触碰
	api.downloads.Store("dev1:ch4", &DownloadTask{
		DeviceID: "dev1", ChannelID: "ch4", State: DownloadStateCompleted,
		UpdatedAt: now - int64(downloadStreamMaxTimeout.Seconds()) - 10,
	})

	api.scanDownloadTasks()

	if task := api.DownloadTask("dev1", "ch1"); task.State != DownloadStateFailed {
		t.Fatalf("starting 超时应标 failed，实际 %s", task.State)
	}
	if task := api.DownloadTask("dev1", "ch2"); task.State != DownloadStateStreaming {
		t.Fatalf("streaming 未超时不应被处理，实际 %s", task.State)
	}
	if task := api.DownloadTask("dev1", "ch3"); task.State != DownloadStateFailed {
		t.Fatalf("streaming 超时应标 failed，实际 %s", task.State)
	}
	if task := api.DownloadTask("dev1", "ch4"); task.State != DownloadStateCompleted {
		t.Fatalf("completed 终态不应被看门狗改动，实际 %s", task.State)
	}
}

// TestDownloadFilesUseSuffixedStreamID 回归测试：下载录像按「下载流 StreamID」
// （通道ID + "_download"）归档，列文件/取文件必须用带后缀的 ID。
// 用裸通道 ID 会查错目录、永远列不到——这正是此前 API 的缺陷。
func TestDownloadFilesUseSuffixedStreamID(t *testing.T) {
	api, root := newFileTestAPI(t)
	const chID = "ch1"
	dlStream := PlayStreamID(chID, 2) // ch1_download

	dateDir := filepath.Join(root, "rtp", dlStream, "2026-12-09")
	if err := os.MkdirAll(dateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dateDir, "a.mp4"), []byte("xxxx"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 带后缀的下载流 ID：能列到
	files, err := api.ListDownloadFiles(dlStream)
	if err != nil || len(files) != 1 {
		t.Fatalf("应列到 1 个文件，err=%v files=%+v", err, files)
	}
	// 裸通道 ID：列不到（旧 API 的 bug 路径）
	files2, _ := api.ListDownloadFiles(chID)
	if len(files2) != 0 {
		t.Fatalf("裸通道 ID 不应列到下载文件，实际 %d 个", len(files2))
	}
	// ResolveDownloadFile 用带后缀 ID 能解析到正确路径
	abs, err := api.ResolveDownloadFile(dlStream, "a.mp4")
	if err != nil {
		t.Fatalf("解析应成功，err=%v", err)
	}
	if !strings.HasSuffix(abs, filepath.Join(dlStream, "2026-12-09", "a.mp4")) {
		t.Fatalf("路径应落在下载流目录，实际 %s", abs)
	}
}