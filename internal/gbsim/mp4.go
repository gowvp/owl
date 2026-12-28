package gbsim

import (
	"context"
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
	audio             bool
}

func (m *MP4) Label() string {
	if m == nil {
		return "内置测试图"
	}
	return filepath.Base(m.file) + " · " + strings.ToUpper(m.codec)
}

func (m *MP4) command(ctx context.Context, probe bool) *exec.Cmd {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file,pipe"}
	if !probe {
		args = append(args, "-re", "-stream_loop", "-1")
	}
	args = append(args, "-f", "mov", "-i", m.file, "-map", "0:V:0", "-map", "0:a:0?", "-c:v", "copy", "-bsf:v", m.codec+"_mp4toannexb", "-c:a", "pcm_alaw", "-ar", "8000", "-ac", "1")
	args = append(args, "-streamid", "0:256", "-streamid", "1:257", "-pes_payload_size", "0", "-omit_video_pes_length", "0", "-muxdelay", "0", "-muxpreload", "0", "-avoid_negative_ts", "make_zero")
	if probe {
		args = append(args, "-frames:v", "1")
	}
	args = append(args, "-flush_packets", "1", "-f", "mpegts", "pipe:1")
	return bgproc.CommandContext(ctx, m.tool, args...)
}

// Probe using the very same remuxer instead of shipping ffprobe. The two
// bitstream filters reject input of the wrong codec before writing anything.
func OpenMP4(tool, file string) (*MP4, error) {
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(file) || !strings.EqualFold(filepath.Ext(file), ".mp4") {
		return nil, errors.New("请选择本地 MP4 文件")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for _, codec := range []string{"h264", "hevc"} {
		m := &MP4{file: file, tool: tool, codec: codec}
		cmd := m.command(ctx, true)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("无法启动内置 FFmpeg: %w", err)
		}
		var video bool
		readErr := readTransport(out, func(p tsProgram) error {
			m.audio = p.audio
			if (codec == "h264" && p.video != 0x1b) || (codec == "hevc" && p.video != 0x24) {
				return errors.New("视频编码不匹配")
			}
			return nil
		}, func(a accessUnit) error {
			if !a.audio {
				video = true
			}
			return nil
		})
		if readErr != nil {
			_ = cmd.Process.Kill()
			_, _ = io.Copy(io.Discard, out)
		}
		if err := cmd.Wait(); err == nil && readErr == nil && video {
			return m, nil
		}
		if ctx.Err() != nil {
			return nil, errors.New("读取视频超时")
		}
	}
	return nil, errors.New("无法封装 MP4，请确认视频为 H.264/H.265，且音轨编码受支持")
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
	mux := psMux{audio: m.audio}
	queue := accessQueue{audio: m.audio, emit: func(a accessUnit) error {
		return send(mux.pack(a), uint64(max(a.dts, 0)))
	}}
	// Every INVITE owns its demuxer, reorder queue, and independent FFmpeg clock.
	err = readTransport(out, func(p tsProgram) error {
		if p.audio != m.audio || (m.codec == "h264" && p.video != 0x1b) || (m.codec == "hevc" && p.video != 0x24) {
			return errors.New("MP4 流映射变化")
		}
		mux.codec = p.video
		return nil
	}, queue.write)
	if err != nil {
		return fmt.Errorf("FFmpeg 输出中断: %w", err)
	}
	if err := queue.flush(); err != nil {
		return err
	}
	return errors.New("FFmpeg 输出结束")
}
