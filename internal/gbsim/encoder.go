package gbsim

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/internal/bgproc"
)

// transcodeEncoder 描述一种 H.264 转码编码器及其低延迟基线参数。
type transcodeEncoder struct {
	name     string
	hardware bool
	args     []string
}

func (e transcodeEncoder) IsHardware() bool { return e.hardware }

var libx264Encoder = transcodeEncoder{
	name: "libx264",
	args: []string{"-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency",
		"-profile:v", "baseline", "-bf", "0", "-g", "60", "-pix_fmt", "yuv420p"},
}

func nvencEncoder(preset, tune string) transcodeEncoder {
	args := []string{"-c:v", "h264_nvenc"}
	if preset != "" {
		args = append(args, "-preset", preset)
	}
	if tune != "" {
		args = append(args, "-tune", tune)
	}
	args = append(args, "-profile:v", "baseline", "-bf", "0", "-g", "60", "-pix_fmt", "yuv420p")
	return transcodeEncoder{name: "h264_nvenc", hardware: true, args: args}
}

// transcodeCandidates 按平台优先使用独立显卡/核显硬编码，最后回退到软件 libx264。
func transcodeCandidates() []transcodeEncoder {
	libx264 := libx264Encoder
	qsv := transcodeEncoder{
		name:     "h264_qsv",
		hardware: true,
		args: []string{"-c:v", "h264_qsv", "-preset", "veryfast", "-profile:v", "baseline",
			"-bf", "0", "-g", "60", "-pix_fmt", "nv12"},
	}
	amf := transcodeEncoder{
		name:     "h264_amf",
		hardware: true,
		args: []string{"-c:v", "h264_amf", "-usage", "lowlatency", "-profile:v", "66",
			"-bf", "0", "-g", "60", "-pix_fmt", "nv12"},
	}
	mf := transcodeEncoder{
		name:     "h264_mf",
		hardware: true,
		args: []string{"-c:v", "h264_mf", "-hw_encoding", "1", "-profile:v", "66",
			"-bf", "0", "-g", "60", "-pix_fmt", "nv12"},
	}
	videotoolbox := transcodeEncoder{
		name:     "h264_videotoolbox",
		hardware: true,
		args: []string{"-c:v", "h264_videotoolbox", "-profile:v", "baseline",
			"-bf", "0", "-g", "60", "-pix_fmt", "yuv420p"},
	}
	switch runtime.GOOS {
	case "windows":
		// NVENC 新版本使用 p1/p2 预设，旧版 FFmpeg 使用 fast 等命名；两种都尝试。
		return []transcodeEncoder{
			nvencEncoder("p1", "ll"),
			amf,
			qsv,
			mf,
			nvencEncoder("fast", "ll"),
			libx264,
		}
	case "darwin":
		return []transcodeEncoder{videotoolbox, libx264}
	case "linux":
		return []transcodeEncoder{nvencEncoder("p1", "ll"), qsv, nvencEncoder("fast", "ll"), libx264}
	default:
		return []transcodeEncoder{libx264}
	}
}

type encoderCacheEntry struct {
	selected transcodeEncoder
	err      error
}

var (
	encoderCacheMu sync.Mutex
	encoderCache   = map[string]encoderCacheEntry{}
)

func toolCacheKey(tool string) string {
	if fi, err := os.Stat(tool); err == nil {
		return fmt.Sprintf("%s|%d|%d", tool, fi.Size(), fi.ModTime().UnixNano())
	}
	return tool
}

// selectTranscodeEncoder 返回当前 FFmpeg 与设备上实际可用、优先级最高的 H.264 编码器。
func selectTranscodeEncoder(tool string) (transcodeEncoder, error) {
	tool = strings.TrimSpace(tool)
	if tool == "" {
		return transcodeEncoder{}, errors.New("未找到 FFmpeg")
	}
	key := toolCacheKey(tool)
	encoderCacheMu.Lock()
	if entry, ok := encoderCache[key]; ok {
		encoderCacheMu.Unlock()
		return entry.selected, entry.err
	}
	encoderCacheMu.Unlock()

	selected, err := detectTranscodeEncoder(tool)
	encoderCacheMu.Lock()
	encoderCache[key] = encoderCacheEntry{selected: selected, err: err}
	encoderCacheMu.Unlock()
	return selected, err
}

func detectTranscodeEncoder(tool string) (transcodeEncoder, error) {
	compiled, err := compiledEncoders(tool)
	if err != nil {
		return transcodeEncoder{}, err
	}
	for _, candidate := range transcodeCandidates() {
		if !compiled[candidate.name] {
			continue
		}
		if !candidate.hardware {
			return candidate, nil
		}
		if err := testHardwareEncoder(tool, candidate); err == nil {
			return candidate, nil
		}
	}
	return transcodeEncoder{}, errors.New("未找到可用的 H.264 编码器（需要 FFmpeg 支持 libx264 或设备硬件编码器）")
}

func compiledEncoders(tool string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := bgproc.CommandContext(ctx, tool, "-nostdin", "-hide_banner", "-encoders")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("无法读取 FFmpeg 编码器列表: %s", firstLine(msg))
	}
	result := make(map[string]bool)
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 {
			result[fields[1]] = true
		}
	}
	return result, nil
}

// testHardwareEncoder 用原始画面实际初始化编码器，确认驱动和硬件可用。
// 使用 rawvideo 管道输入，兼容精简单编 FFmpeg（不依赖 lavfi）。
func testHardwareEncoder(tool string, enc transcodeEncoder) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// 256x144 YUV420P，3 帧中性灰画面。
	frame := bytes.Repeat([]byte{128}, 256*144*3/2)
	input := bytes.Repeat(frame, 3)
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", "256x144", "-r", "5",
		"-i", "pipe:0", "-frames:v", "3"}
	args = append(args, enc.args...)
	args = append(args, "-an", "-f", "mpegts", "pipe:1")
	var stderr bytes.Buffer
	cmd := bgproc.CommandContext(ctx, tool, args...)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("%s 初始化超时", enc.name)
	}
	if err != nil {
		return fmt.Errorf("%s 初始化失败: %s", enc.name, firstLine(strings.TrimSpace(stderr.String())))
	}
	return nil
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}
