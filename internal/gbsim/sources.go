package gbsim

import (
	"errors"
	"path/filepath"
	"strings"
)

const (
	SourceFile = "file"
	SourceLive = "live"
	maxSources = 32
)

// Source 是模拟器媒体源库条目，可绑定到任意模拟通道。
type Source struct {
	ID               string
	Kind             string
	Name             string
	Path             string
	URL              string
	Transcode        bool
	TranscodeEncoder string
	VideoCodec       string
	AudioCodec       string
	Width            int
	Height           int
	FPS              float64
	SampleRate       int
	AudioChannels    int
	Duration         float64
	Available        bool
	Error            string
}

func (s Source) label() string {
	if s.Kind == SourceLive {
		label := "直播流 · " + redactLiveURL(s.URL)
		if s.VideoCodec != "" {
			label += " · " + s.VideoCodec
			if s.AudioCodec != "" {
				label += " + " + s.AudioCodec
			}
		}
		return label
	}
	if s.Name != "" {
		return s.Name
	}
	return filepath.Base(s.Path)
}

func (s *Source) applyProbe(info ProbeInfo) {
	s.VideoCodec = info.VideoCodec
	s.AudioCodec = info.AudioCodec
	s.Width = info.Width
	s.Height = info.Height
	s.FPS = info.FPS
	s.SampleRate = info.SampleRate
	s.AudioChannels = info.AudioChannels
	s.Duration = info.Duration
	s.Available = info.Available
	s.Error = info.Error
	s.TranscodeEncoder = ""
	if s.Transcode && (s.Kind == SourceLive || s.Kind == SourceFile) {
		s.TranscodeEncoder = info.TranscodeEncoder
	}
}

func sourceIndex(sources []Source, id string) int {
	for i := range sources {
		if sources[i].ID == id {
			return i
		}
	}
	return -1
}

func newSourceID(sources []Source, kind string) string {
	prefix := "video-"
	if kind == SourceLive {
		prefix = "live-"
	}
	for {
		id := prefix + token()[:8]
		if sourceIndex(sources, id) < 0 {
			return id
		}
	}
}

// pickDefaultSource 优先返回首个可用媒体源，用于旧流程或未显式指定源的通道。
func pickDefaultSource(sources []Source) string {
	for _, src := range sources {
		if src.Available {
			return src.ID
		}
	}
	if len(sources) > 0 {
		return sources[0].ID
	}
	return ""
}

// assignAddedSource 为空通道或指向不可用源的通道自动绑定新加入的可用源。
func assignAddedSource(channels []Channel, sources []Source, addedID string) []Channel {
	idx := sourceIndex(sources, addedID)
	if idx < 0 {
		return channels
	}
	added := sources[idx]
	out := append([]Channel{}, channels...)
	hasAvailable := false
	for _, src := range sources {
		if src.Available {
			hasAvailable = true
			break
		}
	}
	for i := range out {
		cur := out[i].SourceID
		if cur == "" || sourceIndex(sources, cur) < 0 {
			if added.Available || !hasAvailable {
				out[i].SourceID = added.ID
			}
			continue
		}
		if added.Available && !sources[sourceIndex(sources, cur)].Available {
			out[i].SourceID = added.ID
		}
	}
	return out
}

func clipName(name string) string {
	name = strings.TrimSpace(name)
	if runes := []rune(name); len(runes) > 96 {
		return string(runes[:96])
	}
	return name
}

func probeSource(tool string, src Source) (source, ProbeInfo, error) {
	switch src.Kind {
	case SourceLive:
		live, info := ProbeLive(tool, src.URL, src.Transcode)
		if !info.Available {
			return nil, info, errors.New(info.Error)
		}
		return live, info, nil
	default:
		m, info := ProbeMP4(tool, src.Path, src.Transcode)
		if m == nil {
			return nil, info, errors.New(info.Error)
		}
		return m, info, nil
	}
}
