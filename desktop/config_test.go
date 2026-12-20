package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/owl/internal/conf"
)

func testLayout(t *testing.T) Layout {
	t.Helper()
	root := t.TempDir()
	layout := Layout{Data: filepath.Join(root, "data"), Assets: filepath.Join(root, "assets")}
	for _, path := range []string{filepath.Join(layout.Assets, "www", "index.html"), layout.MediaExecutable()} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return layout
}

func TestPrepareConfigAndMedia(t *testing.T) {
	l := testLayout(t)
	bc, err := l.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if bc.ConfigDir != filepath.Join(l.Data, "configs") || bc.WebDir != filepath.Join(l.Assets, "www") {
		t.Fatalf("unexpected paths: %+v", bc)
	}
	p := filepath.Join(bc.ConfigDir, "zlm.ini")
	contents, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"secret=" + bc.Media.Secret, "port=18080", "port=18554", "tcpPort=20000", "port_range=20001-20100"} {
		if !strings.Contains(string(contents), term) {
			t.Errorf("missing %s", term)
		}
	}
	if bc.Media.Secret == "" {
		t.Fatal("empty secret")
	}
	bc.Server.AI.Disabled = true
	if err := conf.WriteConfig(bc, bc.ConfigPath); err != nil {
		t.Fatal(err)
	}
	updated := append(contents, []byte("\n# user edit\n")...)
	if err := os.WriteFile(p, updated, 0600); err != nil {
		t.Fatal(err)
	}
	next, err := l.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if !next.Server.AI.Disabled || next.Media.Secret != bc.Media.Secret {
		t.Fatal("configuration reset")
	}
	after, err := os.ReadFile(p)
	if err != nil || string(after) != string(updated) {
		t.Fatal("zlm configuration overwritten")
	}
}

// TestMissingAssets 检查没有原生程序时仍能准备内嵌服务。
func TestMissingAssets(t *testing.T) {
	l := testLayout(t)
	if err := os.Remove(l.MediaExecutable()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prepare(); err != nil {
		t.Fatal(err)
	}
}

func TestMismatchedMediaPort(t *testing.T) {
	l := testLayout(t)
	bc, err := l.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	bc.Media.HTTPPort++
	if err := conf.WriteConfig(bc, bc.ConfigPath); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prepare(); err == nil {
		t.Fatal("expected a mismatched HTTP port error")
	}
}

func TestSnapshotConfig(t *testing.T) {
	for _, v := range []string{"[api]\nsecret=test", "[ffmpeg]\nbin=/usr/bin/ffmpeg\nsnap=%s -i %s -y -f mjpeg -frames:v 1 -an %s\n[http]\nport=18080", "[ffmpeg]\nlog=./log"} {
		out := configureSnapshot(strings.Split(v, "\n"))
		text := strings.Join(out, "\n")
		if !strings.Contains(text, "bin="+snapshotBinary()) || !strings.Contains(text, "snap="+snapshotCommand) || strings.Join(configureSnapshot(out), "\n") != text {
			t.Fatal(text)
		}
	}
	custom := "[ffmpeg]\nbin=/opt/ffmpeg\nsnap=custom"
	if strings.Join(configureSnapshot(strings.Split(custom, "\n")), "\n") != custom {
		t.Fatal("overwrote custom snapshot settings")
	}
}

// TestRemoteMediaWithoutINI 确保旧远端配置不依赖本机媒体资源。
func TestRemoteMediaWithoutINI(t *testing.T) {
	layout := testLayout(t)
	cfg := conf.DefaultConfig()
	cfg.Media.IP = "zlm"
	if err := os.MkdirAll(layout.ConfigDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := conf.WriteConfig(&cfg, filepath.Join(layout.ConfigDir(), "config.toml")); err != nil {
		t.Fatal(err)
	}
	loaded, err := layout.Prepare()
	if err != nil || loaded.Media.IP != "zlm" {
		t.Fatal("remote configuration", err)
	}
	bridge, err := NewPlayerBridge(layout, loaded.Server.HTTP.Port)
	if err != nil {
		t.Fatal(err)
	}
	bridge.Close()
}
