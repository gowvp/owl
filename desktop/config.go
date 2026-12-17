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
	return resolveLayout(exe, runtime.GOOS, os.UserConfigDir)
}

func resolveLayout(exe, goos string, userConfigDir func() (string, error)) (Layout, error) {
	assets := filepath.Dir(exe)
	if goos == "windows" || goos == "linux" {
		// A portable installation must not depend on APPDATA/XDG_CONFIG_HOME
		// or the shell's current working directory.
		return Layout{Data: assets, Assets: assets}, nil
	}
	if goos == "darwin" && filepath.Base(assets) == "MacOS" {
		assets = filepath.Join(filepath.Dir(assets), "Resources")
	}
	data, err := userConfigDir()
	if err != nil {
		return Layout{}, err
	}
	return Layout{Data: filepath.Join(data, "Owl"), Assets: assets}, nil
}

func (l Layout) Portable() bool    { return filepath.Clean(l.Data) == filepath.Clean(l.Assets) }
func (l Layout) ConfigDir() string { return filepath.Join(l.Data, "configs") }

// LegacyDataDir is only used for migration from earlier desktop releases.
// A fresh portable installation never depends on it.
func LegacyDataDir() (string, error) {
	data, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "Owl"), nil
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
	dir := l.ConfigDir()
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

const snapshotCommand = `"%s" -i "%s" -y -f mjpeg -frames:v 1 -an "%s"`

func snapshotBinary() string {
	if runtime.GOOS == "windows" {
		return "./ffmpeg-snap.exe"
	}
	return "./ffmpeg-snap"
}

// Only migrate stock ZLM values. Preserve custom executables and commands.
func configureSnapshot(lines []string) []string {
	section := ""
	start, bin, snap := -1, -1, -1
	for i, line := range lines {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
			section = strings.ToLower(text)
			if section == "[ffmpeg]" {
				start = i
			}
			continue
		}
		if section != "[ffmpeg]" {
			continue
		}
		key, _, ok := strings.Cut(text, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "bin":
			bin = i
		case "snap":
			snap = i
		}
	}
	if start < 0 {
		return append(lines, "[ffmpeg]", "bin="+snapshotBinary(), "snap="+snapshotCommand, "")
	}
	var add []string
	if bin < 0 {
		add = append(add, "bin="+snapshotBinary())
	} else {
		_, v, _ := strings.Cut(lines[bin], "=")
		switch strings.TrimSpace(v) {
		case "", "ffmpeg", "ffmpeg.exe", "./ffmpeg", "./ffmpeg.exe", "/usr/bin/ffmpeg":
			lines[bin] = "bin=" + snapshotBinary()
		default:
			if strings.TrimSpace(v) != snapshotBinary() {
				return lines
			}
		}
	}
	if snap < 0 {
		add = append(add, "snap="+snapshotCommand)
	} else {
		_, v, _ := strings.Cut(lines[snap], "=")
		if strings.TrimSpace(v) == "%s -i %s -y -f mjpeg -frames:v 1 -an %s" {
			lines[snap] = "snap=" + snapshotCommand
		}
	}
	if len(add) == 0 {
		return lines
	}
	return append(lines[:start+1:start+1], append(add, lines[start+1:]...)...)
}

func (l Layout) prepareMedia(bc *conf.Bootstrap) error {
	path := filepath.Join(bc.ConfigDir, "zlm.ini")
	if _, err := os.Stat(path); err == nil {
		return l.relocateLegacyMediaRoot(path)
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
	// ZLM resolves relative paths against its executable directory. Keeping
	// ../media in a portable config lets the complete folder be moved.
	root := filepath.ToSlash(filepath.Join(l.Data, "media"))
	if l.Portable() {
		root = "../media"
	}
	// Store HLS/default recordings/snapshots outside the replaceable ZLM
	// runtime directory (and outside the signed macOS application bundle).
	content := fmt.Sprintf("[api]\nsecret=%s\nsnapRoot=%s/snap\n[http]\nport=%d\nsslport=0\nrootPath=%s\n[rtsp]\nport=18554\nsslport=0\n[rtmp]\nport=1935\nsslport=0\n[shell]\nport=0\n[rtc]\nport=%s\ntcpPort=%s\n[rtp_proxy]\nport=10000\nport_range=%s\n[protocol]\nhls_save_path=%s\nmp4_save_path=%s\n[hook]\nenable=0\n", bc.Media.Secret, root, bc.Media.HTTPPort, root, port, port, fmt.Sprintf("%d-%d", start+1, end), root, root)
	content += "[ffmpeg]\nbin=" + snapshotBinary() + "\nsnap=" + snapshotCommand + "\n"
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
