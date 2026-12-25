package gbsim

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
)

const maxUploadSize = 256 << 20

type settings struct {
	Config   Config
	Channels []Channel
	Sources  []Source
	// 兼容旧版单一媒体源配置，读取后迁移，新配置不再写出。
	Video      string `toml:",omitempty"`
	VideoName  string `toml:",omitempty"`
	StreamURL  string `toml:",omitempty"`
	SourceType string `toml:",omitempty"`
}

type SessionState struct {
	State
	Config     Config
	Running    bool
	Source     string
	SourceType string
	StreamURL  string
	Sources    []Source
}

func legacySourceMode(s settings) string {
	if s.SourceType == SourceLive || s.SourceType == SourceFile {
		return s.SourceType
	}
	if s.StreamURL != "" && s.Video == "" {
		return SourceLive
	}
	return SourceFile
}

// Session owns the device and serializes all writes to its TOML configuration.
type Session struct {
	mu       sync.Mutex
	path     string
	settings settings
	device   *Device
	logs     []string
	tool     string
	closed   bool
}

func OpenSession(path string, defaults Config) (*Session, error) {
	s := &Session{path: path, settings: settings{Config: defaults, Channels: []Channel{}}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := toml.Unmarshal(data, &s.settings); err != nil {
		return nil, err
	}
	s.migrate()
	return s, nil
}

func (s *Session) migrate() {
	if len(s.settings.Sources) == 0 {
		var added *Source
		mode := legacySourceMode(s.settings)
		if mode == SourceLive && strings.TrimSpace(s.settings.StreamURL) != "" {
			added = &Source{
				ID:   "live-legacy",
				Kind: SourceLive,
				Name: clipName(liveSourceLabel(s.settings.StreamURL)),
				URL:  s.settings.StreamURL,
			}
		} else if strings.TrimSpace(s.settings.Video) != "" {
			name := s.settings.VideoName
			if name == "" {
				name = filepath.Base(s.settings.Video)
			}
			added = &Source{
				ID:   "video-legacy",
				Kind: SourceFile,
				Name: clipName(name),
				Path: s.settings.Video,
			}
		}
		if added != nil {
			s.settings.Sources = []Source{*added}
			for i := range s.settings.Channels {
				if s.settings.Channels[i].SourceID == "" {
					s.settings.Channels[i].SourceID = added.ID
				}
			}
		}
	}
	s.settings.Video = ""
	s.settings.VideoName = ""
	s.settings.StreamURL = ""
	s.settings.SourceType = ""
}

func (s *Session) save(next settings) error {
	data, err := toml.Marshal(next)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".simulator-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	if err := errors.Join(writeErr, syncErr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	s.settings = next
	return nil
}

func summarizeSources(sources []Source) (label, kind, streamURL string) {
	switch len(sources) {
	case 0:
		return "", "", ""
	case 1:
		label = sources[0].label()
		kind = sources[0].Kind
		if kind == SourceLive {
			streamURL = sources[0].URL
		}
		return label, kind, streamURL
	}
	label = fmt.Sprintf("%d 个媒体源", len(sources))
	for _, src := range sources {
		if src.Kind == SourceLive {
			kind = SourceLive
			streamURL = src.URL
			break
		}
	}
	return label, kind, streamURL
}

func (s *Session) Status() SessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := State{Channels: append([]Channel{}, s.settings.Channels...), Log: append([]string{}, s.logs...)}
	if s.device != nil {
		state = s.device.State()
	}
	// 与平台通道列表保持一致按编号升序，避免模拟器界面逆序展示导致选错通道。
	slices.SortFunc(state.Channels, func(a, b Channel) int { return strings.Compare(a.ID, b.ID) })
	sources := make([]Source, len(s.settings.Sources))
	copy(sources, s.settings.Sources)
	label, kind, streamURL := summarizeSources(sources)
	return SessionState{
		State:      state,
		Config:     s.settings.Config,
		Running:    s.device != nil,
		Source:     label,
		SourceType: kind,
		StreamURL:  streamURL,
		Sources:    sources,
	}
}

func (s *Session) Save(cfg Config) error {
	return s.SaveConfig(cfg, &cfg.Password)
}

// SaveConfig keeps the previous password unless a new value is supplied.
func (s *Session) SaveConfig(cfg Config, password *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	cfg.Password = s.settings.Config.Password
	if password != nil {
		cfg.Password = *password
	}
	if !validID.MatchString(cfg.Platform) || !validID.MatchString(cfg.Device) || cfg.Device == cfg.Platform {
		return errors.New("平台与设备编号应为不同的 20 位数字")
	}
	host, port, err := net.SplitHostPort(cfg.Server)
	n, parseErr := strconv.Atoi(port)
	if err != nil || host == "" || parseErr != nil || n < 1 || n > 65535 {
		return errors.New("请输入有效的平台地址和端口")
	}
	next := s.settings
	next.Config = cfg
	return s.save(next)
}

func (s *Session) Start(tool string) error { return s.StartLocal(tool, "", "") }

func (s *Session) StartLocal(tool, server, platform string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("模拟器已关闭或正在运行")
	}
	if len(s.settings.Sources) == 0 {
		return errors.New("请先选择视频或填写直播流地址")
	}
	if len(s.settings.Channels) == 0 {
		return errors.New("请先添加模拟通道")
	}
	next := s.settings
	next.Sources = append([]Source{}, next.Sources...)
	next.Channels = append([]Channel{}, next.Channels...)
	needed := make(map[string]bool)
	for i := range next.Channels {
		if next.Channels[i].SourceID == "" {
			next.Channels[i].SourceID = pickDefaultSource(next.Sources)
		}
		if next.Channels[i].SourceID == "" || sourceIndex(next.Sources, next.Channels[i].SourceID) < 0 {
			return fmt.Errorf("通道 %s 未选择有效的媒体源", next.Channels[i].Name)
		}
		needed[next.Channels[i].SourceID] = true
	}
	opened := make(map[string]source)
	var failures []string
	for i := range next.Sources {
		src := next.Sources[i]
		if !needed[src.ID] {
			continue
		}
		media, info, err := probeSource(tool, src)
		src.applyProbe(info)
		next.Sources[i] = src
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", src.label(), err))
			continue
		}
		opened[src.ID] = media
	}
	if err := s.save(next); err != nil {
		return err
	}
	if len(failures) > 0 {
		return errors.New("媒体源不可用：" + strings.Join(failures, "；"))
	}
	channelSources := make(map[string]source, len(next.Channels))
	for _, ch := range next.Channels {
		channelSources[ch.ID] = opened[ch.SourceID]
	}
	cfg := next.Config
	if server != "" {
		cfg.Server = server
		cfg.Platform = platform
	}
	d, err := startSources(cfg, next.Channels, channelSources, nil)
	if err != nil {
		return err
	}
	s.logs = nil
	s.tool = tool
	s.device = d
	return nil
}

func (s *Session) AddVideo(tool, file, name string, transcode ...bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addVideoLocked(tool, file, name, len(transcode) > 0 && transcode[0])
}

// Video 保留旧接口名称，等价于向媒体源库添加视频文件。
func (s *Session) Video(tool, file, name string) error { return s.AddVideo(tool, file, name) }

func (s *Session) addVideoLocked(tool, file, name string, transcode bool) error {
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if len(s.settings.Sources) >= maxSources {
		return fmt.Errorf("媒体源最多 %d 个", maxSources)
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	stat, err := os.Stat(abs)
	if err != nil || !stat.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(abs), ".mp4") {
		return errors.New("请选择本地 MP4 文件")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(abs)
	}
	name = clipName(filepath.Base(name))
	tr := transcode
	var info ProbeInfo
	if tool == "" {
		info.Error = "未找到 FFmpeg"
	} else {
		_, info = ProbeMP4(tool, abs, tr)
	}
	src := Source{
		ID:        newSourceID(s.settings.Sources, SourceFile),
		Kind:      SourceFile,
		Name:      name,
		Path:      filepath.Clean(abs),
		Transcode: tr,
	}
	src.applyProbe(info)
	next := s.settings
	next.Sources = append(append([]Source{}, next.Sources...), src)
	next.Channels = assignAddedSource(next.Channels, next.Sources, src.ID)
	return s.save(next)
}

func (s *Session) videosDir(create bool) (string, error) {
	dir := filepath.Join(filepath.Dir(s.path), "simulator-videos")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
	}
	return filepath.Abs(dir)
}

func (s *Session) storeUpload(r io.Reader) (string, error) {
	dir, err := s.videosDir(true)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "video-*.mp4")
	if err != nil {
		return "", err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, maxUploadSize+1))
	err = errors.Join(copyErr, f.Sync(), f.Close())
	if err == nil && (n == 0 || n > maxUploadSize) {
		err = fmt.Errorf("视频须大于 0 且不超过 %d MiB", maxUploadSize>>20)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (s *Session) Upload(tool, name string, r io.Reader, transcode ...bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if len(s.settings.Sources) >= maxSources {
		return fmt.Errorf("媒体源最多 %d 个", maxSources)
	}
	file, err := s.storeUpload(r)
	if err != nil {
		return err
	}
	if err := s.addVideoLocked(tool, file, name, len(transcode) > 0 && transcode[0]); err != nil {
		_ = os.Remove(file)
		return err
	}
	return nil
}

func (s *Session) AddLive(tool, rawURL, name string, transcode ...bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addLiveLocked(tool, rawURL, name, len(transcode) > 0 && transcode[0])
}

// SetLive 保留旧接口名称，将直播流地址加入媒体源库。
func (s *Session) SetLive(rawURL string) error { return s.AddLive("", rawURL, "") }

func (s *Session) addLiveLocked(tool, rawURL, name string, transcode bool) error {
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if len(s.settings.Sources) >= maxSources {
		return fmt.Errorf("媒体源最多 %d 个", maxSources)
	}
	target, err := parseLiveURL(rawURL)
	if err != nil {
		return err
	}
	var info ProbeInfo
	if tool != "" {
		_, info = ProbeLive(tool, target.url, transcode)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "直播流 · " + redactLiveURL(target.url)
	}
	src := Source{
		ID:        newSourceID(s.settings.Sources, SourceLive),
		Kind:      SourceLive,
		Name:      clipName(name),
		URL:       target.url,
		Transcode: transcode,
	}
	src.applyProbe(info)
	next := s.settings
	next.Sources = append(append([]Source{}, next.Sources...), src)
	next.Channels = assignAddedSource(next.Channels, next.Sources, src.ID)
	return s.save(next)
}

// SetSourceTranscode 切换媒体源是否转码为基线 H.264，并重新解析验证可用性。
func (s *Session) SetSourceTranscode(tool, id string, transcode bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("模拟器已关闭")
	}
	if s.device != nil {
		return errors.New("请先停止模拟器")
	}
	idx := sourceIndex(s.settings.Sources, id)
	if idx < 0 {
		return errors.New("媒体源不存在")
	}
	next := s.settings
	src := next.Sources[idx]
	src.Transcode = transcode
	var info ProbeInfo
	switch {
	case tool == "":
		info.Error = "未找到 FFmpeg"
	case src.Kind == SourceLive:
		_, info = ProbeLive(tool, src.URL, src.Transcode)
	default:
		_, info = ProbeMP4(tool, src.Path, src.Transcode)
	}
	src.applyProbe(info)
	next.Sources[idx] = src
	return s.save(next)
}

func (s *Session) Reprobe(tool, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("模拟器已关闭")
	}
	if s.device != nil {
		return errors.New("请先停止模拟器")
	}
	idx := sourceIndex(s.settings.Sources, id)
	if idx < 0 {
		return errors.New("媒体源不存在")
	}
	next := s.settings
	src := next.Sources[idx]
	var info ProbeInfo
	switch {
	case tool == "":
		info.Error = "未找到 FFmpeg"
	case src.Kind == SourceLive:
		_, info = ProbeLive(tool, src.URL, src.Transcode)
	default:
		_, info = ProbeMP4(tool, src.Path, src.Transcode)
	}
	src.applyProbe(info)
	next.Sources[idx] = src
	return s.save(next)
}

func (s *Session) DeleteSource(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("模拟器已关闭")
	}
	if s.device != nil {
		return errors.New("请先停止模拟器")
	}
	idx := sourceIndex(s.settings.Sources, id)
	if idx < 0 {
		return errors.New("媒体源不存在")
	}
	for _, ch := range s.settings.Channels {
		if ch.SourceID == id {
			return errors.New("该媒体源正在被通道使用，请先更换通道媒体源")
		}
	}
	src := s.settings.Sources[idx]
	next := s.settings
	next.Sources = append(append([]Source{}, next.Sources[:idx]...), next.Sources[idx+1:]...)
	if err := s.save(next); err != nil {
		return err
	}
	if src.Kind == SourceFile {
		if dir, err := s.videosDir(false); err == nil && filepath.Dir(src.Path) == dir {
			_ = os.Remove(src.Path)
		}
	}
	return nil
}

func (s *Session) Change(event, id, name string) error {
	return s.ChangeSource(event, id, name, "")
}

// ChangeSource 更新通道属性或绑定媒体源。SourceID 为空时新增通道取默认可用源，更新通道保持原源。
func (s *Session) ChangeSource(event, id, name, sourceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("模拟器已关闭")
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID != "" && sourceIndex(s.settings.Sources, sourceID) < 0 {
		return errors.New("所选媒体源不存在")
	}
	oldSourceID := ""
	for _, ch := range s.settings.Channels {
		if ch.ID == id {
			oldSourceID = ch.SourceID
			break
		}
	}
	effective := sourceID
	if event == "ADD" && effective == "" {
		effective = pickDefaultSource(s.settings.Sources)
	}
	changedSource := false
	switch event {
	case "ADD":
		changedSource = effective != ""
	case "UPDATE":
		changedSource = sourceID != "" && sourceID != oldSourceID
	}
	var opened source
	if s.device != nil && changedSource {
		idx := sourceIndex(s.settings.Sources, effective)
		if idx < 0 {
			return errors.New("所选媒体源不存在")
		}
		media, info, err := probeSource(s.tool, s.settings.Sources[idx])
		if err != nil {
			msg := info.Error
			if msg == "" {
				msg = err.Error()
			}
			return errors.New("媒体源不可用：" + msg)
		}
		opened = media
	}
	save := func(channels []Channel) error {
		next := s.settings
		next.Channels = channels
		return s.save(next)
	}
	if s.device != nil {
		if event == "ADD" && effective == "" {
			return errors.New("请先添加可用的媒体源")
		}
		channels, ch, err := channelChange(s.settings.Channels, s.settings.Sources, event, id, name, sourceID)
		if err != nil {
			return err
		}
		if err := s.device.changeChannels(event, id, channels, ch, save); err != nil {
			return err
		}
		switch {
		case event == "DEL":
			s.device.SetChannelSource(id, nil)
		case changedSource:
			s.device.SetChannelSource(id, opened)
		}
		return nil
	}
	channels, _, err := channelChange(s.settings.Channels, s.settings.Sources, event, id, name, sourceID)
	if err != nil {
		return err
	}
	return save(channels)
}

func (s *Session) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
}

func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.stop()
}

func (s *Session) stop() {
	if s.device != nil {
		s.device.Close()
		s.logs = s.device.State().Log
		s.device = nil
	}
	s.tool = ""
}
