package gbsim

import (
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
	args = append(args, "-f", "mov", "-i", m.file, "-map", "0:V:0", "-c:v", "copy", "-bsf:v", m.codec+"_mp4toannexb")
	if probe {
		args = append(args, "-frames:v", "1")
	}
	args = append(args, "-flush_packets", "1", "-f", "vob", "pipe:1")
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
		n, readErr := io.Copy(io.Discard, out)
		if err := cmd.Wait(); err == nil && readErr == nil && n >= 2048 {
			return m, nil
		}
		if ctx.Err() != nil {
			return nil, errors.New("读取视频超时")
		}
	}
	return nil, errors.New("无法封装视频，请选择包含 H.264 或 H.265 视频轨道的 MP4")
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
	sector := make([]byte, 2048)
	codec := byte(0x1b)
	if m.codec == "hevc" {
		codec = 0x24
	}
	for {
		if _, err := io.ReadFull(out, sector); err != nil {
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
