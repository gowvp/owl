package gbs

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// DownloadFile 下载归档的录像文件
type DownloadFile struct {
	// Name 文件名，如 2026-12-09-17-13-25-0.mp4
	Name string `json:"name"`
	// Stream 所属通道流 ID
	Stream string `json:"stream"`
	// Date 日期目录 YYYY-MM-DD
	Date string `json:"date"`
	// Size 文件大小（字节）
	Size int64 `json:"size"`
	// ModTime 最后修改时间，Unix 秒
	ModTime int64 `json:"mod_time"`
}

// downloadFileNamePattern 允许的文件名格式。
// 严格白名单，防止路径穿越（不接受 /、..、反斜杠等）。
var downloadFileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.mp4$`)

// downloadStreamPattern 允许的通道流 ID 格式（通道 ID 为字母数字组合）。
var downloadStreamPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var (
	// ErrDownloadFileInvalid 文件名或流 ID 非法（含路径穿越尝试）
	ErrDownloadFileInvalid = errors.New("download file name invalid")
	// ErrDownloadFileNotFound 文件不存在
	ErrDownloadFileNotFound = errors.New("download file not found")
)

// downloadRoot 返回下载归档根目录（绝对化，供文件服务使用）
func (g *GB28181API) downloadRoot() (string, error) {
	base := ""
	if g.cfg != nil {
		base = g.cfg.Server.Recording.StorageDir
	}
	if base == "" {
		base = "./configs/recordings"
	}
	root := filepath.Join(base, downloadSubDir)
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// ListDownloadFiles 列出某通道的下载归档文件，按时间倒序。
// 目录布局：{StorageDir}/{downloadSubDir}/rtp/{stream}/{YYYY-MM-DD}/*.mp4
func (g *GB28181API) ListDownloadFiles(stream string) ([]DownloadFile, error) {
	if !downloadStreamPattern.MatchString(stream) {
		return nil, ErrDownloadFileInvalid
	}
	root, err := g.downloadRoot()
	if err != nil {
		return nil, err
	}
	streamDir := filepath.Join(root, "rtp", stream)
	files := make([]DownloadFile, 0, 8)

	dateDirs, err := os.ReadDir(streamDir)
	if err != nil {
		if os.IsNotExist(err) {
			return files, nil // 无下载记录属正常情况
		}
		return nil, err
	}
	for _, dateDir := range dateDirs {
		if !dateDir.IsDir() || len(dateDir.Name()) != len("2006-01-02") {
			continue
		}
		dirPath := filepath.Join(streamDir, dateDir.Name())
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !downloadFileNamePattern.MatchString(e.Name()) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			files = append(files, DownloadFile{
				Name:    e.Name(),
				Stream:  stream,
				Date:    dateDir.Name(),
				Size:    info.Size(),
				ModTime: info.ModTime().Unix(),
			})
		}
	}

	sort.Slice(files, func(i, j int) bool {
		if files[i].Date != files[j].Date {
			return files[i].Date > files[j].Date
		}
		return files[i].ModTime > files[j].ModTime
	})
	return files, nil
}

// ResolveDownloadFile 校验并返回下载文件的绝对路径。
// 三重防护：文件名白名单 + 流 ID 白名单 + 最终路径必须落在 root 之下。
func (g *GB28181API) ResolveDownloadFile(stream, name string) (string, error) {
	if !downloadStreamPattern.MatchString(stream) || !downloadFileNamePattern.MatchString(name) {
		return "", ErrDownloadFileInvalid
	}
	root, err := g.downloadRoot()
	if err != nil {
		return "", err
	}
	// name 不含日期目录，需在整个 stream 目录下查找（跨日期）
	streamDir := filepath.Join(root, "rtp", stream)
	dateDirs, err := os.ReadDir(streamDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", ErrDownloadFileNotFound
		}
		return "", err
	}
	for _, dateDir := range dateDirs {
		if !dateDir.IsDir() {
			continue
		}
		candidate := filepath.Join(streamDir, dateDir.Name(), name)
		// 关键防护：解析后必须仍以 root 为前缀，杜绝 ../ 穿越
		abs, err := filepath.Abs(candidate)
		if err != nil || !strings.HasPrefix(abs, root+string(os.PathSeparator)) {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			continue
		}
		return abs, nil
	}
	return "", ErrDownloadFileNotFound
}
