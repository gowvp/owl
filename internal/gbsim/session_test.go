package gbsim

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "simulator.toml")
	defaults := Config{Server: "127.0.0.1:15060", Platform: "34010000002000000001", Device: "34010000001110000001"}
	s, err := OpenSession(path, defaults)
	if err != nil {
		t.Fatal(err)
	}
	const id = "34010000001320000001"
	defaults.Password = "local test"
	defaults.Version = "2022"
	defaults.Transport = "UDP"
	if err := s.Save(defaults); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"ADD", "UPDATE", "OFF"} {
		if err := s.Change(event, id, event); err != nil {
			t.Fatal(err)
		}
	}
	s.Stop()
	s.Close()
	reopened, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	st := reopened.Status()
	if st.Running || st.Config != defaults || len(st.Channels) != 1 || st.Channels[0] != (Channel{id, "UPDATE", false}) {
		t.Fatalf("unexpected state: %+v", st)
	}
	if err := reopened.Change("DEL", id, ""); err == nil || len(reopened.Status().Channels) != 1 {
		t.Fatal("deleted the last channel")
	}
	const second = "34010000001320000002"
	if err := reopened.Change("ADD", second, "Second channel"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Change("DEL", second, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if reopened.Change("ADD", second, "cannot persist") == nil || len(reopened.Status().Channels) != 1 {
		t.Fatal("failed disk write changed memory")
	}
}

func TestSessionUploadStartStop(t *testing.T) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "simulator.toml")
	s, err := OpenSession(path, Config{Server: conn.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const id = "34010000001320000001"
	if err := s.Start(tool); err == nil || err.Error() != "请先选择视频" {
		t.Fatalf("expected missing video error, got %v", err)
	}
	if err := s.Upload(tool, "invalid.mp4", bytes.NewBufferString("invalid")); err == nil || s.Status().Source != "" {
		t.Fatal("invalid video accepted")
	}
	video := filepath.Join(dir, "fixture.mp4")
	if out, err := exec.CommandContext(t.Context(), tool, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=10", "-t", "1", "-c:v", "libx264", video).CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v: %s", err, out)
	}
	file, err := os.Open(video)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := s.Upload(tool, "Uploaded.mp4", file); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(tool); err == nil || err.Error() != "请先添加模拟通道" {
		t.Fatalf("expected missing channel error, got %v", err)
	}
	if err := s.Change("ADD", id, "Video channel"); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(tool); err != nil {
		t.Fatal(err)
	}
	if err := s.Change("DEL", id, ""); err == nil || len(s.Status().Channels) != 1 {
		t.Fatal("deleted the last channel while running")
	}
	if err := s.Change("UPDATE", id, "Renamed while running"); err != nil {
		t.Fatal(err)
	}
	s.Stop()
	stopped := s.Status()
	if stopped.Running || !strings.Contains(strings.Join(stopped.Log, "\n"), "SIP → REGISTER") || !strings.Contains(strings.Join(stopped.Log, "\n"), "模拟器已停止") {
		t.Fatalf("diagnostic lost after stop: %+v", stopped.Log)
	}
	reopened, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.Start(tool); err != nil {
		t.Fatal(err)
	}
	st := reopened.Status()
	if !st.Running || st.Source != "Uploaded.mp4" || st.Channels[0].Name != "Renamed while running" {
		t.Fatalf("unexpected restart state: %+v", st)
	}
}

func TestSessionVersionPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "simulator.toml")
	// Legacy configuration has no Version key.
	legacy := []byte("[Config]\nServer = '127.0.0.1:15060'\nPlatform = '34010000002000000001'\nDevice = '34010000001110000001'\n")
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.Status().Config
	if cfg.Version != "2022" {
		t.Fatalf("legacy default: %q", cfg.Version)
	}
	cfg.Version = "2016"
	if err := s.SaveConfig(cfg, nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	reopened, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	if got := reopened.Status().Config.Version; got != "2016" {
		t.Fatalf("reopened version: %q", got)
	}
	cfg.Version = "2010"
	if err := reopened.SaveConfig(cfg, nil); err == nil || reopened.Status().Config.Version != "2016" {
		t.Fatalf("invalid version altered persisted selection")
	}
}
