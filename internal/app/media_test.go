package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/sms"
)

// TestEmbeddedOptions 检查相对媒体路径的解析基准，证书存在时才传入绝对路径。
func TestEmbeddedOptions(t *testing.T) {
	t.Chdir(t.TempDir())
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "zlm.ini")
	opts, err := embeddedOptions(config)
	if err != nil || opts.ConfigPath != config || opts.AssetDir != dir || opts.SSLPath != "" {
		t.Fatalf("without certificate: %+v, %v", opts, err)
	}
	cert := filepath.Join(dir, "default.pem")
	if err := os.WriteFile(cert, nil, 0600); err != nil {
		t.Fatal(err)
	}
	opts, err = embeddedOptions(config)
	if err != nil || opts.AssetDir != dir || opts.SSLPath != cert {
		t.Fatalf("with certificate: %+v, %v", opts, err)
	}
}

// TestEmbeddedINI 检查私有配置不继承外部回调和密钥，也不修改媒体监听。
func TestEmbeddedINI(t *testing.T) {
	node := sms.MediaServer{Ports: sms.MediaServerPorts{HTTP: 18080}, RTPPortRange: "20000-20100"}
	source := "[api]\nsecret=old\n[hook]\nenable=1\non_play=http://external\n[http]\nport=81\n[rtmp]\nport=1935\n[rtc]\nport=8181\ntcpPort=8182\n"
	dir := t.TempDir()
	original := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(original, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		path, cleanup, err := temporaryINI(dir, &node, "")
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := cleanup(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("temporary config remains")
		}
		return string(data)
	}
	out := read()
	for _, key := range []string{"secret=old", "external", "port=81\n", "enable=1"} {
		if strings.Contains(out, key) {
			t.Errorf("retained %s", key)
		}
	}
	for _, key := range []string{"port=18080", "port=1935", "port=8181", "tcpPort=8182", "enable=0"} {
		if !strings.Contains(out, key) {
			t.Errorf("missing %s", key)
		}
	}
	if out == read() || node.Secret != "" {
		t.Fatal("secret reused")
	}
	if data, err := os.ReadFile(original); err != nil || string(data) != source {
		t.Fatal("original config changed")
	}
}

func TestEmbeddedINILegacyDesktopPaths(t *testing.T) {
	source := "[http]\nrootPath=../media\n[protocol]\nmp4_save_path=/custom/recordings\n[ffmpeg]\nbin=./ffmpeg-snap\n"
	helper := filepath.Join(t.TempDir(), "zlm", "ffmpeg-snap")
	got := runtimeINI(source, &sms.MediaServer{}, "test", helper)
	for _, want := range []string{"rootPath=./media", "mp4_save_path=/custom/recordings", "bin=" + filepath.ToSlash(helper)} {
		if !strings.Contains(got, want+"\n") {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
}

// TestOwlEngineEntry 用独立端口验证未指定引擎时默认启动 Go-ZLM 并能播放。
func TestOwlEngineEntry(t *testing.T) {
	if os.Getenv("OWL_ENGINE_INTEGRATION") != "1" {
		t.Skip("设置 OWL_ENGINE_INTEGRATION=1 运行真实监听测试")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir("configs", 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := func() int {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = filepath.Join(dir, "configs")
	cfg.ConfigPath = filepath.Join(cfg.ConfigDir, "config.toml")
	cfg.Server.AI.Disabled = true
	cfg.Server.Recording.Disabled = true
	cfg.Server.Username = "fixture"
	cfg.Server.Password = "fixture"
	cfg.Server.HTTP.Port = listener.Addr().(*net.TCPAddr).Port
	cfg.Sip.Port = 0
	cfg.Media.HTTPPort = port()
	if cfg.Media.Engine != "" {
		t.Fatalf("expected unspecified engine, got %q", cfg.Media.Engine)
	}
	rtmp, rtsp := port(), port()
	ini := fmt.Sprintf("[general]\nlisten_ip=127.0.0.1\n[http]\nsslport=0\n[rtsp]\nport=%d\nsslport=0\n[rtmp]\nport=%d\nsslport=0\n[rtc]\nport=0\ntcpPort=0\nsignalingPort=0\nsignalingSslPort=0\n[rtp_proxy]\nport=0\n[shell]\nport=0\n", rtsp, rtmp)
	if err := os.WriteFile(filepath.Join(cfg.ConfigDir, "zlm.ini"), []byte(ini), 0600); err != nil {
		t.Fatal(err)
	}
	if err := conf.WriteConfig(&cfg, cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	SetBuildInfo("0.0.1", "integration", "local", "test")
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, &cfg, Options{WorkDir: dir, Listener: listener, Ready: func() { close(ready) }})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		for _, p := range []int{cfg.Media.HTTPPort, rtmp, rtsp} {
			l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(p))
			if err != nil {
				t.Error(err)
			} else {
				l.Close()
			}
		}
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+listener.Addr().String()+"/media_engine", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Server.HTTP.APISecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var status sms.EngineStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || !status.Online || status.Active != sms.EngineGoZLM {
		t.Fatal(err, status)
	}
	verifyFirstFrame(t, ctx, rtmp, rtsp)
}

// verifyFirstFrame 通过不同协议推送测试图并解码一帧，避免仅验证端口连通性。
func verifyFirstFrame(t *testing.T, ctx context.Context, rtmp, rtsp int) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("缺少 FFmpeg")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	push := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10", "-c:v", "libx264", "-tune", "zerolatency", "-g", "10", "-f", "flv", fmt.Sprintf("rtmp://127.0.0.1:%d/live/sample", rtmp))
	push.Stderr = os.Stderr
	if err := push.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if err := push.Wait(); err != nil && push.ProcessState.ExitCode() != -1 {
			t.Error(err)
		}
	}()
	time.Sleep(2 * time.Second)
	play := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-rtsp_transport", "tcp", "-i", fmt.Sprintf("rtsp://127.0.0.1:%d/live/sample", rtsp), "-frames:v", "1", "-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
	play.Stderr = os.Stderr
	raw, err := play.Output()
	if err != nil || len(raw) != 160*90*3 {
		t.Fatal(err, len(raw))
	}
}
