package gbsim

import (
	"context"
	"testing"
)

func TestParseFFmpegInfo(t *testing.T) {
	text := `Input #0, mov,mp4, from 'sample.mp4':
  Duration: 00:01:02.50, start: 0.000000, bitrate: 123 kb/s
  Stream #0:0(und): Video: h264 (High) (avc1 / 0x31637661), yuv420p(tv), 1280x720, 29.97 fps, 29.97 tbr, 90k tbn (default)
  Stream #0:1(und): Audio: aac (LC), 48000 Hz, stereo, fltp, 128 kb/s (default)`
	info := parseFFmpegInfo(text)
	if info.Duration != 62.5 || info.VideoCodec != "H264" || info.Width != 1280 || info.Height != 720 ||
		info.FPS != 29.97 || info.AudioCodec != "AAC" || info.SampleRate != 48000 || info.AudioChannels != 2 {
		t.Fatalf("unexpected probe info: %+v", info)
	}
	if normalizeVideoCodec("hevc") != "H265" || normalizeAudioCodec("pcm_alaw") != "G711A" || normalizeAudioCodec("pcm_mulaw") != "G711U" {
		t.Fatal("codec normalization mismatch")
	}
}

type labelSource struct{ label string }

func (l labelSource) Label() string { return l.label }
func (l labelSource) play(context.Context, func([]byte, uint64) error) error {
	return nil
}

func TestDeviceChannelSources(t *testing.T) {
	const platform, device = "34010000002000000001", "34010000001110000001"
	const channel = "34010000001320000001"
	channels := []Channel{{ID: channel, Name: "Source channel", SourceID: "src-a", Online: true}}
	d, err := startSources(Config{Server: "127.0.0.1:15060", Platform: platform, Device: device}, channels, map[string]source{channel: labelSource{"A"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.mu.Lock()
	got := d.sources[channel].Label()
	d.mu.Unlock()
	if got != "A" {
		t.Fatalf("channel source = %q", got)
	}
	d.SetChannelSource(channel, labelSource{"B"})
	d.mu.Lock()
	got = d.sources[channel].Label()
	d.mu.Unlock()
	if got != "B" {
		t.Fatalf("updated channel source = %q", got)
	}
	d.SetChannelSource(channel, nil)
	d.mu.Lock()
	_, ok := d.sources[channel]
	d.mu.Unlock()
	if ok {
		t.Fatal("channel source was not removed")
	}
}
