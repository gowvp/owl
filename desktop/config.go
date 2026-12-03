// Package desktop contains the desktop host's platform-independent setup.
package desktop

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/gowvp/owl/internal/conf"
)

type Layout struct {
	Data, Assets string
}

func DefaultLayout() (Layout, error) {
	exe, err := os.Executable()
	if err != nil {
		return Layout{}, err
	}
	assets := filepath.Dir(exe)
	if runtime.GOOS == "darwin" && filepath.Base(assets) == "MacOS" {
		assets = filepath.Join(filepath.Dir(assets), "Resources")
	}
	data, err := os.UserConfigDir()
	if err != nil {
		return Layout{}, err
	}
	return Layout{Data: filepath.Join(data, "Owl"), Assets: assets}, nil
}

func (l Layout) MediaExecutable() string {
	name := "MediaServer"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(l.Assets, "zlm", name)
}

func (l Layout) Prepare() (*conf.Bootstrap, error) {
	if _, err := os.Stat(filepath.Join(l.Assets, "www", "index.html")); err != nil {
		return nil, fmt.Errorf("missing web frontend: %w", err)
	}
	if _, err := os.Stat(l.MediaExecutable()); err != nil {
		return nil, fmt.Errorf("missing ZLMediaKit: %w", err)
	}
	dir := filepath.Join(l.Data, "configs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "config.toml")
	bc := conf.DefaultConfig()
	bc.Media.HTTPPort = 18080
	bc.Media.Secret = strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := conf.WriteConfig(&bc, path); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := conf.SetupConfig(&bc, path); err != nil {
		return nil, err
	}
	bc.ConfigDir, bc.ConfigPath = dir, path
	bc.WebDir = filepath.Join(l.Assets, "www")
	if bc.Media.Type != "zlm" || bc.Media.IP != "127.0.0.1" {
		return nil, fmt.Errorf("desktop requires local ZLM (Media.Type=zlm, Media.IP=127.0.0.1)")
	}
	if err := l.prepareMedia(&bc); err != nil {
		return nil, err
	}
	if err := loadMediaConfig(&bc); err != nil {
		return nil, err
	}
	return &bc, nil
}

// Write a complete initial set of overrides. ZLM fills in its other defaults.
// Existing zlm.ini is never overwritten; it can be edited alongside config.toml.
func (l Layout) prepareMedia(bc *conf.Bootstrap) error {
	path := filepath.Join(bc.ConfigDir, "zlm.ini")
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	port, rest, ok := strings.Cut(bc.Media.RTPPortRange, "-")
	start, e1 := strconv.Atoi(port)
	end, e2 := strconv.Atoi(rest)
	if !ok || e1 != nil || e2 != nil || start < 1024 || end <= start || end > 65535 {
		return fmt.Errorf("invalid Media.RTPPortRange")
	}
	if bc.Media.Secret == "" {
		bc.Media.Secret = strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	// Use non-privileged ports across all three desktop operating systems.
	content := fmt.Sprintf("[api]\nsecret=%s\n[http]\nport=%d\nsslport=0\nrootPath=%s\n[rtsp]\nport=18554\nsslport=0\n[rtmp]\nport=1935\nsslport=0\n[shell]\nport=0\n[rtc]\nport=%s\ntcpPort=%s\n[rtp_proxy]\nport=10000\nport_range=%s\n[hook]\nenable=0\n", bc.Media.Secret, bc.Media.HTTPPort, filepath.ToSlash(filepath.Join(l.Data, "media")), port, port, fmt.Sprintf("%d-%d", start+1, end))
	return os.WriteFile(path, []byte(content), 0600)
}

// Read the actual persistent ZLM secret, and reject a mismatched HTTP port
// instead of letting the backend connect to an unrelated process.
func loadMediaConfig(bc *conf.Bootstrap) error {
	file, err := os.Open(filepath.Join(bc.ConfigDir, "zlm.ini"))
	if err != nil {
		return err
	}
	defer file.Close()
	section := ""
	secret := ""
	port := ""
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if section == "api" && key == "secret" {
			secret = value
		}
		if section == "http" && key == "port" {
			port = value
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9_]+$`).MatchString(secret) {
		return fmt.Errorf("configs/zlm.ini: invalid api.secret")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n != bc.Media.HTTPPort || n < 1024 || n > 65535 {
		return fmt.Errorf("configs/zlm.ini [http] port must match config.toml Media.HTTPPort (non-privileged port)")
	}
	bc.Media.Secret = secret
	return nil
}
