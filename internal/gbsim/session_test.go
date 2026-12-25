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
	if st.Running || st.Config != defaults || len(st.Sources) != 0 || len(st.Channels) != 1 ||
		st.Channels[0].ID != id || st.Channels[0].Name != "UPDATE" || st.Channels[0].Online {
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

func TestSessionLiveTranscodePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "simulator.toml")
	s, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLive("nonexistent-sim-ffmpeg", "rtsp://127.0.0.1:554/live", "转码直播", true); err != nil {
		t.Fatal(err)
	}
	st := s.Status()
	if len(st.Sources) != 1 || !st.Sources[0].Transcode || st.Sources[0].Available || st.Sources[0].Error == "" {
		t.Fatalf("unexpected transcode source state: %+v", st.Sources)
	}
	if err := s.SetSourceTranscode("nonexistent-sim-ffmpeg", st.Sources[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if st = s.Status(); len(st.Sources) != 1 || st.Sources[0].Transcode {
		t.Fatalf("transcode flag was not cleared: %+v", st.Sources)
	}
	s.Close()
	reopened, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if st = reopened.Status(); len(st.Sources) != 1 || st.Sources[0].Transcode {
		t.Fatalf("transcode flag not persisted: %+v", st.Sources)
	}
}

func TestSessionLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "simulator.toml")
	legacy := `Video = '/tmp/legacy.mp4'
VideoName = 'legacy.mp4'
SourceType = 'file'
[Config]
Server = '127.0.0.1:15060'
Platform = '34010000002000000001'
Device = '34010000001110000001'
[[Channels]]
ID = '34010000001320000001'
Name = 'Old channel'
Online = true
`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := s.Status()
	if len(st.Sources) != 1 || st.Sources[0].ID != "video-legacy" || st.Sources[0].Kind != SourceFile ||
		st.Sources[0].Path != "/tmp/legacy.mp4" || st.Sources[0].Name != "legacy.mp4" {
		t.Fatalf("legacy source not migrated: %+v", st.Sources)
	}
	if len(st.Channels) != 1 || st.Channels[0].SourceID != "video-legacy" || st.Source != "legacy.mp4" {
		t.Fatalf("legacy channel binding missing: %+v, source=%q", st.Channels, st.Source)
	}
	if err := s.Change("UPDATE", "34010000001320000001", "Renamed"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "VideoName") || !strings.Contains(string(data), "Sources") {
		t.Fatalf("legacy fields were not replaced: %s", data)
	}
}

func TestSessionMediaLibraryAndStartStop(t *testing.T) {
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
	if err := s.Start(tool); err == nil || err.Error() != "请先选择视频或填写直播流地址" {
		t.Fatalf("expected missing source error, got %v", err)
	}
	if err := s.Upload(tool, "invalid.mp4", bytes.NewBufferString("invalid")); err != nil {
		t.Fatalf("invalid video should be recorded as unavailable: %v", err)
	}
	st := s.Status()
	if len(st.Sources) != 1 || st.Sources[0].Available || st.Sources[0].Error == "" || st.Source != "invalid.mp4" {
		t.Fatalf("unexpected invalid source state: %+v, source=%q", st.Sources, st.Source)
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
	st = s.Status()
	if len(st.Sources) != 2 {
		t.Fatalf("expected two sources, got %+v", st.Sources)
	}
	valid := st.Sources[1]
	if valid.Name != "Uploaded.mp4" || !valid.Available || valid.Error != "" || valid.VideoCodec != "H264" ||
		valid.Width != 320 || valid.Height != 180 || valid.FPS != 10 || valid.Duration <= 0 {
		t.Fatalf("unexpected probe result: %+v", valid)
	}
	if err := s.Start(tool); err == nil || err.Error() != "请先添加模拟通道" {
		t.Fatalf("expected missing channel error, got %v", err)
	}
	if err := s.Change("ADD", id, "Video channel"); err != nil {
		t.Fatal(err)
	}
	st = s.Status()
	if len(st.Channels) != 1 || st.Channels[0].SourceID != valid.ID {
		t.Fatalf("channel should bind available source: %+v", st.Channels)
	}
	if err := s.Start(tool); err != nil {
		t.Fatal(err)
	}
	if !s.Status().Running {
		t.Fatal("simulator should be running")
	}
	if err := s.AddLive(tool, "rtsp://127.0.0.1:8554/live", "running"); err == nil {
		t.Fatal("add live source while running should fail")
	}
	if err := s.Upload(tool, "x.mp4", bytes.NewBufferString("x")); err == nil {
		t.Fatal("upload while running should fail")
	}
	if err := s.ChangeSource("UPDATE", id, "Video channel", st.Sources[0].ID); err == nil {
		t.Fatal("switching to unavailable source while running should fail")
	}
	if err := s.Change("UPDATE", id, "Renamed while running"); err != nil {
		t.Fatal(err)
	}
	if err := s.Change("DEL", id, ""); err == nil || len(s.Status().Channels) != 1 {
		t.Fatal("deleted the last channel while running")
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
	rst := reopened.Status()
	if !rst.Running || len(rst.Sources) != 2 || rst.Channels[0].Name != "Renamed while running" ||
		rst.Channels[0].SourceID != valid.ID {
		t.Fatalf("unexpected restart state: %+v", rst)
	}
}
