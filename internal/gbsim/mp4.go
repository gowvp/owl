package gbsim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gowvp/owl/internal/bgproc"
)

// MP4 is immutable. Each INVITE has an independent playback clock and process.
type MP4 struct {
	file, tool, codec string
	transcode         bool
	encoder           transcodeEncoder
}

func (m *MP4) Label() string {
	if m == nil {
		return "内置测试图"
	}
	label := filepath.Base(m.file) + " · " + strings.ToUpper(m.codec)
	if m.transcode {
		label += " · 转码基线"
	}
	return label
}

func (m *MP4) command(ctx context.Context, probe bool) *exec.Cmd {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file,pipe"}
	if !probe {
		args = append(args, "-re", "-stream_loop", "-1")
	}
	args = append(args, "-f", "mov", "-i", m.file, "-map", "0:V:0")
	if m.transcode {
		encoder := m.encoder
		if len(encoder.args) == 0 {
			encoder = libx264Encoder
		}
		args = append(args, encoder.args...)
		args = append(args, "-an")
	} else {
		args = append(args, "-c:v", "copy", "-bsf:v", m.codec+"_mp4toannexb")
	}
	if probe {
		args = append(args, "-frames:v", "1")
	}
	args = append(args, "-flush_packets", "1", "-f", "vob", "pipe:1")
	return bgproc.CommandContext(ctx, m.tool, args...)
}

func readMP4Meta(tool, file string) (ProbeInfo, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "info", "-protocol_whitelist", "file,pipe", "-f", "mov", "-i", file}
	cmd := bgproc.CommandContext(ctx, tool, args...)
	stderr := &capBuffer{limit: 64 << 10}
	cmd.Stderr = stderr
	cmd.Stdout = io.Discard
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return ProbeInfo{}, "读取视频信息超时"
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return ProbeInfo{}, fmt.Sprintf("无法启动内置 FFmpeg: %v", err)
		}
	}
	info := parseFFmpegInfo(stderr.buf.String())
	if info.VideoCodec == "" && info.AudioCodec == "" && info.Duration == 0 {
		return info, "无法解析视频信息"
	}
	return info, ""
}

func remuxProbe(ctx context.Context, tool, file, codec string, transcode bool, encoder transcodeEncoder) error {
	m := &MP4{file: file, tool: tool, codec: codec, transcode: transcode, encoder: encoder}
	cmd := m.command(ctx, true)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("无法启动内置 FFmpeg: %w", err)
	}
	n, readErr := io.Copy(io.Discard, out)
	if err := cmd.Wait(); err == nil && readErr == nil && n >= 2048 {
		return nil
	}
	return errors.New("remux probe failed")
}

// ProbeMP4 解析 MP4 元数据并用真实封装路径验证可用性，不额外依赖 ffprobe。
// transcode 开启时自动选择可用硬件/软件编码器转码为基线 H.264，仅输出视频轨。
func ProbeMP4(tool, file string, transcode ...bool) (*MP4, ProbeInfo) {
	stat, err := os.Stat(file)
	if err != nil || !stat.Mode().IsRegular() || !filepath.IsAbs(file) || !strings.EqualFold(filepath.Ext(file), ".mp4") {
		return nil, ProbeInfo{Error: "请选择本地 MP4 文件"}
	}
	info, metaErr := readMP4Meta(tool, file)
	if metaErr != "" {
		info.Error = metaErr
		return nil, info
	}
	if info.VideoCodec == "" {
		info.Error = "未找到视频轨道"
		return nil, info
	}
	var codec string
	switch info.VideoCodec {
	case "H264":
		codec = "h264"
	case "H265":
		codec = "hevc"
	default:
		info.Error = fmt.Sprintf("不支持的视频编码 %s（仅支持 H.264、H.265）", info.VideoCodec)
		return nil, info
	}
	tr := len(transcode) > 0 && transcode[0]
	var encoder transcodeEncoder
	if tr {
		selected, err := selectTranscodeEncoder(tool)
		if err != nil {
			info.Error = err.Error()
			return nil, info
		}
		encoder = selected
		codec = "h264"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := remuxProbe(ctx, tool, file, codec, tr, encoder); err != nil {
		if ctx.Err() != nil {
			info.Error = "读取视频超时"
		} else if strings.Contains(err.Error(), "无法启动内置 FFmpeg") {
			info.Error = err.Error()
		} else if tr {
			info.Error = "无法转码视频，请检查 H.264 编码器是否可用"
		} else {
			info.Error = "无法封装视频，请选择包含 H.264 或 H.265 视频轨道的 MP4"
		}
		return nil, info
	}
	if tr {
		info.TranscodeEncoder = encoder.name
	}
	info.Available = true
	info.Error = ""
	return &MP4{file: file, tool: tool, codec: codec, transcode: tr, encoder: encoder}, info
}

// OpenMP4 兼容旧调用：探测成功后返回可播放源。
func OpenMP4(tool, file string) (*MP4, error) {
	m, info := ProbeMP4(tool, file)
	if m == nil {
		if info.Error == "" {
			return nil, errors.New("无法打开 MP4 视频")
		}
		return nil, errors.New(info.Error)
	}
	return m, nil
}

func (m *MP4) play(parent context.Context, send func([]byte, uint64) error) error {
	ctx, cancel := context.WithCancel(parent)
	cmd := m.command(ctx, false)
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		return err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	// FFmpeg's MPEG-2 PS muxer emits 2048-byte sectors, each with its own SCR.
	// Insert the GB stream map after each system header, before the first PES.
	reader := bufio.NewReaderSize(out, 64<<10)
	sector := make([]byte, 2048)
	codec := byte(0x1b)
	if m.codec == "hevc" {
		codec = 0x24
	}
	for {
		if _, err := io.ReadFull(reader, sector); err != nil {
			return fmt.Errorf("FFmpeg 输出中断: %w", err)
		}
		if !bytes.HasPrefix(sector, []byte{0, 0, 1, 0xba}) {
			return errors.New("无效的 PS 包")
		}
		b := sector[4:9]
		scr := uint64(b[0]&0x38)<<27 | uint64(b[0]&3)<<28 | uint64(b[1])<<20 | uint64(b[2]&0xf8)<<12 | uint64(b[2]&3)<<13 | uint64(b[3])<<5 | uint64(b[4])>>3
		ps := sector
		off := 14 + int(sector[13]&7)
		if bytes.HasPrefix(sector[off:], []byte{0, 0, 1, 0xbb}) {
			off += 6 + int(binary.BigEndian.Uint16(sector[off+4:]))
			if off+4 > len(sector) || sector[off+3]&0xf0 != 0xe0 {
				return errors.New("无效的 PS 视频流")
			}
			ps = append(sector[:off:off], programMap(codec, sector[off+3])...)
			ps = append(ps, sector[off:]...)
		}
		if err := send(ps, scr); err != nil {
			return err
		}
	}
}
