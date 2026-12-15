//go:build simulator

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gowvp/owl/internal/gbsim"
)

// Release builds embed the verified helper. Never search PATH for an executable.
var ffmpegData []byte

func (h *interfaceHandler) chooseSource(file string) (*gbsim.MP4, error) {
	if h.tool == "" {
		if len(ffmpegData) == 0 {
			return nil, errors.New("当前开发构建未嵌入 FFmpeg，请先运行打包脚本")
		}
		dir, err := os.MkdirTemp("", "owl-sim-*")
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, "ffmpeg")
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		if err := os.WriteFile(path, ffmpegData, 0700); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		h.tool = path
	}
	return gbsim.OpenMP4(h.tool, file)
}
