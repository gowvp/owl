//go:build simulator

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// Release builds embed the verified helper. Never search PATH for an executable.
var ffmpegData []byte

func (h *interfaceHandler) prepareTool() (string, error) {
	if h.tool == "" {
		if len(ffmpegData) == 0 {
			return "", errors.New("当前开发构建未嵌入 FFmpeg，请先运行打包脚本")
		}
		dir, err := os.MkdirTemp("", "owl-sim-*")
		if err != nil {
			return "", err
		}
		path := filepath.Join(dir, "ffmpeg")
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		if err := os.WriteFile(path, ffmpegData, 0700); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
		h.tool = path
	}
	return h.tool, nil
}
