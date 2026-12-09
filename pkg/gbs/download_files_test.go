package gbs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/owl/internal/conf"
)

// newFileTestAPI 构造一个 StorageDir 指向临时目录的 API
func newFileTestAPI(t *testing.T) (*GB28181API, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &conf.Bootstrap{}
	cfg.Server.Recording.StorageDir = dir
	api := &GB28181API{cfg: cfg}
	root, err := api.downloadRoot()
	if err != nil {
		t.Fatalf("downloadRoot: %v", err)
	}
	return api, root
}

func TestDownloadFileInvalidNames(t *testing.T) {
	api, _ := newFileTestAPI(t)

	// 路径穿越与非法文件名必须全部拒绝
	badNames := []string{
		"../../../etc/passwd",
		"..%2f..%2fetc%2fpasswd",
		"/etc/passwd",
		"a/b.mp4",
		`a\b.mp4`,
		".hidden.mp4",
		"noext",
		"x.mp4.exe",
		"",
		"....mp4",
	}
	for _, name := range badNames {
		if _, err := api.ResolveDownloadFile("ch1", name); !errors.Is(err, ErrDownloadFileInvalid) && !errors.Is(err, ErrDownloadFileNotFound) {
			t.Errorf("文件名 %q 应被拒绝，实际 err=%v", name, err)
		}
	}

	// 非法流 ID 也必须拒绝
	badStreams := []string{"../ch1", "a/b", "", "x/../../y"}
	for _, s := range badStreams {
		if _, err := api.ResolveDownloadFile(s, "a.mp4"); !errors.Is(err, ErrDownloadFileInvalid) {
			t.Errorf("流 ID %q 应被拒绝，实际 err=%v", s, err)
		}
	}
}

func TestResolveDownloadFileHappyPath(t *testing.T) {
	api, root := newFileTestAPI(t)

	// 按 ZLM 实际布局创建文件：{root}/rtp/{stream}/{date}/xxx.mp4
	full := filepath.Join(root, "rtp", "ch1", "2026-12-09")
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "2026-12-09-17-13-25-0.mp4"
	target := filepath.Join(full, name)
	if err := os.WriteFile(target, []byte("fake-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}

	abs, err := api.ResolveDownloadFile("ch1", name)
	if err != nil {
		t.Fatalf("合法文件应解析成功，err=%v", err)
	}
	if abs != target {
		t.Fatalf("解析路径应为 %s，实际 %s", target, abs)
	}

	// 不存在的文件
	if _, err := api.ResolveDownloadFile("ch1", "missing.mp4"); !errors.Is(err, ErrDownloadFileNotFound) {
		t.Fatalf("不存在的文件应返回 ErrDownloadFileNotFound，实际 %v", err)
	}
}

func TestListDownloadFiles(t *testing.T) {
	api, root := newFileTestAPI(t)

	// 空目录：返回空列表而非错误
	files, err := api.ListDownloadFiles("ch1")
	if err != nil {
		t.Fatalf("无目录时应返回空列表，err=%v", err)
	}
	if len(files) != 0 {
		t.Fatalf("应为空列表，实际 %d 个", len(files))
	}

	// 造两个日期目录、三个文件（其中一个是非法文件名应被忽略）
	for _, d := range []string{"2026-12-08", "2026-12-09"} {
		if err := os.MkdirAll(filepath.Join(root, "rtp", "ch1", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(date, name, content string) {
		if err := os.WriteFile(filepath.Join(root, "rtp", "ch1", date, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("2026-12-08", "a.mp4", "aa")
	write("2026-12-09", "b.mp4", "bbbb")
	write("2026-12-09", "not-mp4.txt", "cc") // 非 mp4 应被忽略

	files, err = api.ListDownloadFiles("ch1")
	if err != nil {
		t.Fatalf("列出失败: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("应只列出 2 个 mp4，实际 %d 个: %+v", len(files), files)
	}
	// 倒序：2026-12-09 在前
	if files[0].Date != "2026-12-09" || files[0].Name != "b.mp4" {
		t.Fatalf("应按日期倒序，首个应为 12-09/b.mp4，实际 %s/%s", files[0].Date, files[0].Name)
	}
	if files[0].Size != 4 {
		t.Fatalf("文件大小应为 4，实际 %d", files[0].Size)
	}
	if files[1].Size != 2 {
		t.Fatalf("第二个文件大小应为 2，实际 %d", files[1].Size)
	}
}

func TestDownloadRecordPathUnderStorageDir(t *testing.T) {
	api, root := newFileTestAPI(t)
	got := api.downloadRecordPath()
	want := filepath.Join("", root) // downloadRecordPath 返回 {StorageDir}/device-download
	_ = want
	if !filepath.IsAbs(got) && !filepath.IsAbs(root) {
		// downloadRecordPath 用 cfg 原始值，这里只校验后缀与子目录名
	}
	if filepath.Base(got) != downloadSubDir {
		t.Fatalf("下载路径应以 %s 结尾，实际 %s", downloadSubDir, got)
	}
	// 关键：必须落在 StorageDir 下（而非 ZLM 工作目录）
	cfgDir := api.cfg.Server.Recording.StorageDir
	if !filepath.HasPrefix(filepath.Clean(got), filepath.Clean(cfgDir)) {
		t.Fatalf("下载路径 %s 应位于 StorageDir %s 之下", got, cfgDir)
	}
}
