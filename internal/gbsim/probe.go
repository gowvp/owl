package gbsim

import (
	"bytes"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// ProbeInfo 是媒体源解析结果，随源保存在 simulator.toml 中供界面展示。
type ProbeInfo struct {
	VideoCodec       string
	AudioCodec       string
	Width            int
	Height           int
	FPS              float64
	SampleRate       int
	AudioChannels    int
	Duration         float64
	TranscodeEncoder string
	Available        bool
	Error            string
}

var (
	durationRE   = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)
	sizeRE       = regexp.MustCompile(`(?:^|[,\s])(\d{2,5})x(\d{2,5})(?:[,\s]|$)`)
	fpsRE        = regexp.MustCompile(`([\d.]+)\s*fps`)
	sampleRateRE = regexp.MustCompile(`(\d+)\s*Hz`)
	channelsRE   = regexp.MustCompile(`\d+\s*Hz,\s*([^,]+)`)
)

// parseFFmpegInfo 从 FFmpeg 的 info 日志中解析时长与首条视频、音频流信息。
func parseFFmpegInfo(text string) ProbeInfo {
	var info ProbeInfo
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if m := durationRE.FindStringSubmatch(line); len(m) == 4 {
			h, _ := strconv.Atoi(m[1])
			min, _ := strconv.Atoi(m[2])
			sec, _ := strconv.ParseFloat(m[3], 64)
			info.Duration = float64(h*3600+min*60) + sec
		}
		if !strings.Contains(line, "Stream #0:") {
			continue
		}
		if strings.Contains(line, "Video:") && info.VideoCodec == "" {
			info.VideoCodec = normalizeVideoCodec(codecAfter(line, "Video:"))
			if m := sizeRE.FindStringSubmatch(line); len(m) == 3 {
				info.Width, _ = strconv.Atoi(m[1])
				info.Height, _ = strconv.Atoi(m[2])
			}
			if m := fpsRE.FindStringSubmatch(line); len(m) == 2 {
				if v, err := strconv.ParseFloat(m[1], 64); err == nil {
					info.FPS = math.Round(v*100) / 100
				}
			}
		} else if strings.Contains(line, "Audio:") && info.AudioCodec == "" {
			info.AudioCodec = normalizeAudioCodec(codecAfter(line, "Audio:"))
			if m := sampleRateRE.FindStringSubmatch(line); len(m) == 2 {
				info.SampleRate, _ = strconv.Atoi(m[1])
			}
			if m := channelsRE.FindStringSubmatch(line); len(m) == 2 {
				info.AudioChannels = parseChannelLayout(m[1])
			}
		}
	}
	return info
}

func codecAfter(line, marker string) string {
	idx := strings.Index(line, marker)
	if idx < 0 {
		return ""
	}
	fields := strings.Fields(line[idx+len(marker):])
	if len(fields) == 0 {
		return ""
	}
	return strings.Trim(fields[0], "(),")
}

func normalizeVideoCodec(raw string) string {
	switch strings.ToLower(raw) {
	case "h264", "avc1", "avc":
		return "H264"
	case "hevc", "h265", "hev1", "hvc1":
		return "H265"
	default:
		return strings.ToUpper(raw)
	}
}

func normalizeAudioCodec(raw string) string {
	switch strings.ToLower(raw) {
	case "aac":
		return "AAC"
	case "pcm_alaw", "g711a", "alaw":
		return "G711A"
	case "pcm_mulaw", "g711u", "mulaw":
		return "G711U"
	default:
		return strings.ToUpper(raw)
	}
}

func parseChannelLayout(raw string) int {
	raw = strings.TrimSpace(strings.ToLower(raw))
	switch {
	case strings.HasPrefix(raw, "mono"):
		return 1
	case strings.HasPrefix(raw, "stereo"):
		return 2
	case strings.HasPrefix(raw, "quad"):
		return 4
	case strings.HasPrefix(raw, "2.1"):
		return 3
	case strings.HasPrefix(raw, "4.0"):
		return 4
	case strings.HasPrefix(raw, "5.0"), strings.HasPrefix(raw, "5.1"):
		return 6
	case strings.HasPrefix(raw, "6.1"):
		return 7
	case strings.HasPrefix(raw, "7.1"):
		return 8
	}
	fields := strings.Fields(raw)
	if len(fields) > 0 {
		if n, err := strconv.Atoi(fields[0]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// capBuffer 限制 FFmpeg 日志写入量，避免异常输入耗尽内存。
type capBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if remaining := c.limit - c.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			c.buf.Write(p[:remaining])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}
