package gbsim

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/internal/bgproc"
)

type liveTarget struct {
	url       string
	scheme    string
	whitelist string
	inputArgs []string
}

// parseLiveURL 校验直播流地址并返回 FFmpeg 输入参数。仅支持 RTSP/RTMP/UDP(MPEG-TS)。
func parseLiveURL(raw string) (liveTarget, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return liveTarget{}, errors.New("请填写直播流地址")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return liveTarget{}, errors.New("直播流地址格式不正确")
	}
	switch strings.ToLower(u.Scheme) {
	case "rtsp":
		return liveTarget{
			url:       raw,
			scheme:    "rtsp",
			whitelist: "pipe,rtsp,rtp,tcp,udp",
			inputArgs: []string{"-rtsp_transport", "tcp"},
		}, nil
	case "rtmp":
		return liveTarget{
			url:       raw,
			scheme:    "rtmp",
			whitelist: "pipe,rtmp,tcp",
			inputArgs: []string{"-rtmp_buffer", "0", "-rtmp_live", "live"},
		}, nil
	case "udp":
		host, port, err := net.SplitHostPort(u.Host)
		n, perr := strconv.Atoi(port)
		if err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
			return liveTarget{}, errors.New("udp 地址需包含有效端口，例如 udp://239.0.0.1:1234")
		}
		return liveTarget{
			url:       raw,
			scheme:    "udp",
			whitelist: "pipe,udp,rtp",
			inputArgs: []string{"-f", "mpegts"},
		}, nil
	default:
		return liveTarget{}, errors.New("仅支持 rtsp://、rtmp://、udp:// 直播流地址")
	}
}

func liveSourceLabel(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return "直播流 · " + redactLiveURL(raw)
}

func redactLiveURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), "***")
		}
	}
	return u.String()
}

// Live 表示网络直播流媒体源；每次 INVITE 独立拉流，断线自动重连。
type Live struct {
	url       string
	tool      string
	target    liveTarget
	codecs    codecInfo
	transcode bool
	encoder   transcodeEncoder
}

func (l *Live) Label() string {
	label := "直播流 · " + redactLiveURL(l.url)
	if l.codecs.videoName != "" {
		label += " · " + l.codecs.videoName
		if l.codecs.audioName != "" {
			label += " + " + l.codecs.audioName
		}
	}
	return label
}

func (l *Live) ffmpegArgs(probe bool) []string {
	level := "error"
	// 推流阶段编码已知，RTSP/RTMP 用极小探测缓存避免启动时积压一段码流再突发写出；
	// UDP 依赖首包发现 PAT/PMT，保持温和的探测窗口。
	analyzed, probesize := "0", "32768"
	if probe {
		level = "info"
		analyzed, probesize = "1000000", "500000"
	} else if l.target.scheme == "udp" {
		analyzed, probesize = "1000000", "500000"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", level, "-protocol_whitelist", l.target.whitelist}
	if l.target.scheme != "udp" {
		// UDP 本身没有预读队列，不额外加 nobuffer，避免丢失首个 PAT/PMT。
		args = append(args, "-fflags", "nobuffer")
	}
	args = append(args, "-analyzeduration", analyzed, "-probesize", probesize)
	args = append(args, l.target.inputArgs...)
	args = append(args, "-i", l.url, "-map", "0:V:0", "-map", "0:a:0?")
	if l.transcode {
		// 可选的兼容模式：优先设备硬件编码，回退软件 libx264，输出无 B 帧的基线 H.264。
		encoder := l.encoder
		if len(encoder.args) == 0 {
			encoder = libx264Encoder
		}
		args = append(args, encoder.args...)
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-c", "copy")
	}
	args = append(args, "-muxdelay", "0", "-muxpreload", "0",
		"-flush_packets", "1", "-f", "mpegts", "pipe:1")
	return args
}

// ProbeLive 校验地址并用同一条 FFmpeg 链路探测可推送编码与流信息。
// transcode 开启时会自动选择设备可用硬件编码器（回退 libx264），并实际验证转码与封装链路。
// 探测失败时仍返回 Live 与带 Error 的 ProbeInfo，便于界面记录不可用原因。
func ProbeLive(tool, rawURL string, transcode ...bool) (*Live, ProbeInfo) {
	target, err := parseLiveURL(rawURL)
	if err != nil {
		return nil, ProbeInfo{Error: err.Error()}
	}
	l := &Live{url: target.url, tool: tool, target: target, transcode: len(transcode) > 0 && transcode[0]}
	if l.transcode {
		enc, err := selectTranscodeEncoder(tool)
		if err != nil {
			return l, ProbeInfo{Error: err.Error()}
		}
		l.encoder = enc
	}
	codecs, info, err := l.probe()
	if l.transcode {
		info.TranscodeEncoder = l.encoder.name
	}
	if err != nil {
		info.Available = false
		info.Error = err.Error()
		return l, info
	}
	l.codecs = codecs
	info.Available = true
	info.Error = ""
	return l, info
}

func OpenLive(tool, rawURL string) (*Live, error) {
	l, info := ProbeLive(tool, rawURL)
	if l == nil || !info.Available {
		if info.Error != "" {
			return nil, errors.New(info.Error)
		}
		return nil, errors.New("无法读取直播流")
	}
	return l, nil
}

func mapAudioCodec(name string) (byte, string, error) {
	switch strings.ToLower(name) {
	case "aac":
		return 0x0f, "AAC", nil
	case "pcm_alaw", "g711a", "alaw":
		return 0x90, "G711A", nil
	case "pcm_mulaw", "g711u", "mulaw":
		return 0x91, "G711U", nil
	default:
		return 0, "", fmt.Errorf("不支持的音频编码 %s（仅支持 AAC、G711A、G711U）", name)
	}
}

func audioReady(d *tsDemuxer, name string) bool {
	if d.audioPID == 0 {
		return true
	}
	if d.audioType == 0x0f {
		return true
	}
	return name != ""
}

func (l *Live) probe() (codecInfo, ProbeInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	cmd := bgproc.CommandContext(ctx, l.tool, l.ffmpegArgs(true)...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return codecInfo{}, ProbeInfo{}, err
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return codecInfo{}, ProbeInfo{}, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return codecInfo{}, ProbeInfo{}, fmt.Errorf("无法启动 FFmpeg: %w", err)
	}
	var mu sync.Mutex
	var audioName, lastLine string
	var stderrBuf strings.Builder
	const maxStderr = 256 << 10
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		sc := bufio.NewScanner(errPipe)
		sc.Buffer(make([]byte, 0, 4096), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			mu.Lock()
			lastLine = line
			if stderrBuf.Len() < maxStderr {
				stderrBuf.WriteString(line)
				stderrBuf.WriteByte('\n')
			}
			if audioName == "" {
				if parsed := parseFFmpegInfo(line); parsed.AudioCodec != "" {
					audioName = parsed.AudioCodec
				}
			}
			mu.Unlock()
		}
	}()
	defer func() {
		cancel()
		<-stderrDone
		_ = cmd.Wait()
	}()

	demux := newTSDemuxer()
	videoSeen := false
	demux.onPES = func(pid int, p tsPES) error {
		if pid == demux.videoPID && len(p.payload) > 0 {
			videoSeen = true
		}
		return nil
	}
	buf := make([]byte, tsPacketSize)
	reader := bufio.NewReaderSize(out, 64<<10)
	var probeErr error
	for {
		mu.Lock()
		name := audioName
		mu.Unlock()
		if videoSeen && demux.havePMT && audioReady(demux, name) {
			break
		}
		if _, err := io.ReadFull(reader, buf); err != nil {
			mu.Lock()
			line := lastLine
			mu.Unlock()
			if ctx.Err() == context.DeadlineExceeded {
				probeErr = errors.New("连接直播流超时，请检查地址或网络")
			} else if line != "" {
				probeErr = fmt.Errorf("无法读取直播流: %s", line)
			} else {
				probeErr = errors.New("无法读取直播流")
			}
			break
		}
		if err := demux.feed(buf); err != nil {
			probeErr = fmt.Errorf("直播流封装异常: %w", err)
			break
		}
	}
	mu.Lock()
	parsed := parseFFmpegInfo(stderrBuf.String())
	mu.Unlock()
	if probeErr != nil {
		return codecInfo{}, parsed, probeErr
	}
	var info codecInfo
	switch demux.videoType {
	case 0x1b:
		info.video, info.videoName, parsed.VideoCodec = 0x1b, "H264", "H264"
	case 0x24:
		info.video, info.videoName, parsed.VideoCodec = 0x24, "H265", "H265"
	default:
		return codecInfo{}, parsed, errors.New("不支持的视频编码（仅支持 H.264、H.265）")
	}
	if demux.audioPID != 0 {
		mu.Lock()
		name := audioName
		mu.Unlock()
		if name != "" {
			psType, label, err := mapAudioCodec(name)
			if err != nil {
				return codecInfo{}, parsed, err
			}
			info.audio, info.audioName, parsed.AudioCodec = psType, label, label
		} else if demux.audioType == 0x0f {
			info.audio, info.audioName, parsed.AudioCodec = 0x0f, "AAC", "AAC"
		} else {
			return codecInfo{}, parsed, errors.New("无法识别直播流音频编码")
		}
	} else {
		parsed.AudioCodec, parsed.SampleRate, parsed.AudioChannels = "", 0, 0
	}
	parsed.Duration = 0
	return info, parsed, nil
}

func (l *Live) play(parent context.Context, send func([]byte, uint64) error) error {
	tl := &tsTimeline{}
	backoff := time.Second
	for {
		if parent.Err() != nil {
			return nil
		}
		started := time.Now()
		err := l.playOnce(parent, send, tl)
		if parent.Err() != nil {
			return nil
		}
		if errors.Is(err, errSourceSend) {
			return err
		}
		if time.Since(started) >= 3*time.Second {
			backoff = time.Second
		}
		timer := time.NewTimer(backoff)
		select {
		case <-parent.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 8*time.Second {
			backoff = 8 * time.Second
		}
	}
}

func (l *Live) playOnce(ctx context.Context, send func([]byte, uint64) error, tl *tsTimeline) error {
	cmd := bgproc.CommandContext(ctx, l.tool, l.ffmpegArgs(false)...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { _ = cmd.Wait() }()
	demux := newTSDemuxer()
	mux := newPSMuxer(l.codecs, tl, send)
	pacer := newLivePacer()
	mux.pace = func(dts uint64) error { return pacer.wait(ctx, dts) }
	demux.onPES = func(pid int, p tsPES) error {
		switch pid {
		case demux.videoPID:
			return mux.onVideo(p)
		case demux.audioPID:
			return mux.onAudio(p)
		}
		return nil
	}
	reader := bufio.NewReaderSize(out, 64<<10)
	buf := make([]byte, tsPacketSize)
	for {
		if _, err := io.ReadFull(reader, buf); err != nil {
			return err
		}
		if err := demux.feed(buf); err != nil {
			return err
		}
	}
}
