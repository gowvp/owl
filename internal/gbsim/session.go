package gbsim

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/pelletier/go-toml/v2"
)

type settings struct {
	Position  PositionState
	Config    Config
	Channels  []Channel
	Video     string
	VideoName string
	External  bool // Explicit opt-in for embedded platform registration; legacy defaults to local.
}

type SessionState struct {
	State
	Config  Config
	Running bool
	Source  string
	Local   bool
}

// Session owns the device and serializes all writes to its TOML configuration.
type Session struct {
	mu       sync.Mutex
	path     string
	settings settings
	device   *Device
	logs     []string
	closed   bool
}

func OpenSession(path string, defaults Config) (*Session, error) {
	if err := defaults.normalizeVersion(); err != nil {
		return nil, err
	}
	if err := defaults.normalizeTransport(); err != nil {
		return nil, err
	}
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
	if err := s.settings.Config.normalizeVersion(); err != nil {
		return nil, err
	}
	if err := s.settings.Config.normalizeTransport(); err != nil {
		return nil, err
	}
	if err := s.settings.Position.Validate(); err != nil {
		return nil, err
	}
	return s, nil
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

func (s *Session) Status() SessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := State{Position: s.settings.Position, Basic: defaultBasic(), Channels: append([]Channel{}, s.settings.Channels...), Log: append([]string{}, s.logs...)}
	if s.device != nil {
		state = s.device.State()
	}
	return SessionState{State: state, Config: s.settings.Config, Running: s.device != nil, Source: s.settings.VideoName, Local: !s.settings.External}
}

func (s *Session) Save(cfg Config) error {
	return s.SaveConfig(cfg, &cfg.Password)
}

// SaveConfig keeps the previous password unless a new value is supplied.
func (s *Session) SaveConfig(cfg Config, password *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if password == nil && (cfg.Server != s.settings.Config.Server || cfg.Platform != s.settings.Config.Platform) {
		password = new("")
	}
	return s.saveConfig(cfg, password, s.settings.External)
}

// SaveEmbeddedConfig changes the platform only after explicit selection.
// Older clients omit local and retain the previously selected target.
func (s *Session) SaveEmbeddedConfig(cfg Config, password *string, local *bool, defaults Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	external := s.settings.External
	if local != nil {
		external = !*local
	}
	if !external {
		cfg.Server, cfg.Platform = defaults.Server, defaults.Platform
	} else {
		if !s.settings.External && (cfg.Server == "" || cfg.Platform == "") {
			return errors.New("请输入外部平台地址和编号")
		}
		if cfg.Server == "" {
			cfg.Server = s.settings.Config.Server
		}
		if cfg.Platform == "" {
			cfg.Platform = s.settings.Config.Platform
		}
	}
	// Never silently reuse credentials when changing the destination.
	if password == nil && (external != s.settings.External || cfg.Server != s.settings.Config.Server || cfg.Platform != s.settings.Config.Platform) {
		password = new("")
	}
	return s.saveConfig(cfg, password, external)
}

func (s *Session) saveConfig(cfg Config, password *string, external bool) error {
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if cfg.Version == "" {
		cfg.Version = s.settings.Config.Version
	}
	if err := cfg.normalizeVersion(); err != nil {
		return err
	}
	if cfg.Transport == "" {
		cfg.Transport = s.settings.Config.Transport
	}
	if err := cfg.normalizeTransport(); err != nil {
		return err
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
	next.External = external
	return s.save(next)
}

// SetVersion persists the protocol declaration for the next registration.
// Running devices must stop before changing their configuration.
func (s *Session) SetVersion(version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if version != "2011" && version != "2016" && version != "2022" {
		return errors.New("国标协议版本仅支持 2011、2016 或 2022")
	}
	if version == s.settings.Config.Version {
		return nil
	}
	next := s.settings
	next.Config.Version = version
	return s.save(next)
}

// SetTransport persists the SIP transport only when stopped.
func (s *Session) SetTransport(transport string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if transport != "UDP" && transport != "TCP" {
		return errors.New("SIP 注册传输仅支持 UDP 或 TCP")
	}
	if transport == s.settings.Config.Transport {
		return nil
	}
	next := s.settings
	next.Config.Transport = transport
	return s.save(next)
}

// SetPosition persists the selected base position and updates a running device.
func (s *Session) SetPosition(position PositionState) error {
	if err := position.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("模拟器已关闭")
	}
	next := s.settings
	next.Position = position
	if err := s.save(next); err != nil {
		return err
	}
	if s.device != nil {
		return s.device.SetPosition(position)
	}
	return nil
}

func (s *Session) Start(tool string) error { return s.StartLocal(tool, "", "") }

func (s *Session) StartLocal(tool, server, platform string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("模拟器已关闭或正在运行")
	}
	if s.settings.Video == "" {
		return errors.New("请先选择视频")
	}
	if len(s.settings.Channels) == 0 {
		return errors.New("请先添加模拟通道")
	}
	src, err := OpenMP4(tool, s.settings.Video)
	if err != nil {
		return err
	}
	cfg := s.settings.Config
	if server != "" && !s.settings.External {
		cfg.Server = server
		cfg.Platform = platform
	}
	s.device, err = startAt(cfg, s.settings.Channels, src, s.settings.Position)
	if err == nil {
		s.logs = nil
	}
	return err
}

func (s *Session) Video(tool, file, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.video(tool, file, name)
}

func (s *Session) video(tool, file, name string) error {
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	if _, err := OpenMP4(tool, file); err != nil {
		return err
	}
	next := s.settings
	next.Video = file
	next.VideoName = name
	return s.save(next)
}

func (s *Session) Upload(tool, name string, r io.Reader) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.device != nil {
		return errors.New("请先停止模拟器")
	}
	const maxSize = 256 << 20
	dir := filepath.Join(filepath.Dir(s.path), "simulator-videos")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "video-*.mp4")
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, maxSize+1))
	if err = errors.Join(copyErr, f.Sync(), f.Close()); err == nil && (n == 0 || n > maxSize) {
		err = fmt.Errorf("视频须大于 0 且不超过 %d MiB", maxSize>>20)
	}
	prev := s.settings.Video
	if err == nil {
		err = s.video(tool, f.Name(), filepath.Base(name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	if filepath.Dir(prev) == dir && prev != f.Name() {
		_ = os.Remove(prev)
	}
	return nil
}

func (s *Session) Change(event, id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("模拟器已关闭")
	}
	save := func(channels []Channel) error {
		next := s.settings
		next.Channels = channels
		return s.save(next)
	}
	if s.device != nil {
		return s.device.change(event, id, name, save)
	}
	channels, _, err := channelChange(s.settings.Channels, event, id, name)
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
}
