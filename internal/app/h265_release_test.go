package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/internal/gbsim"
)

// TestOwlH265ReleaseMatrix exercises the real Owl HTTP API, in-process Go-ZLM,
// GB simulator, and five independent FFmpeg readers. Use a known H265 MP4
// (e.g. camera-style hardware encoded Main profile) via OWL_H265_TEST_SOURCE.
func TestOwlH265ReleaseMatrix(t *testing.T) {
	testOwlReleaseMatrix(t, "hevc", os.Getenv("OWL_H265_TEST_SOURCE"))
}

func TestOwlH264HarnessControl(t *testing.T) {
	testOwlReleaseMatrix(t, "h264", os.Getenv("OWL_H264_CONTROL_SOURCE"))
}

func testOwlReleaseMatrix(t *testing.T, codec, source string) {
	if source == "" {
		t.Skip("set the explicit release test source environment variable")
	}
	source, err := filepath.Abs(source)
	if err != nil {
		t.Fatal(err)
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name", "-of", "default=nw=1:nk=1", source).Output()
	if err != nil || strings.TrimSpace(string(probe)) != codec {
		t.Fatalf("fixture must be %s: %q %v", codec, probe, err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir("configs", 0700); err != nil {
		t.Fatal(err)
	}
	port := func() int {
		t.Helper()
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg := conf.DefaultConfig()
	cfg.Log.Level = "info"
	cfg.ConfigDir = filepath.Join(dir, "configs")
	cfg.ConfigPath = filepath.Join(cfg.ConfigDir, "config.toml")
	cfg.SimulatorFFmpeg = ffmpeg
	cfg.Server.AI.Disabled = true
	cfg.Server.Recording.Disabled = true
	cfg.Server.Username = "release-fixture"
	cfg.Server.Password = "fixture-only"
	cfg.Server.HTTP.Port = listener.Addr().(*net.TCPAddr).Port
	cfg.Sip.Port = port()
	cfg.Sip.Host = "127.0.0.1"
	cfg.Sip.Password = "fixture-sip-password"
	cfg.Media.Engine = "go-zlm"
	cfg.Media.IP = "127.0.0.1"
	cfg.Media.WebHookIP = "127.0.0.1"
	cfg.Media.SDPIP = "localhost"
	cfg.Media.HTTPPort = port()
	mediaRange := port()
	if mediaRange > 65520 {
		mediaRange -= 16
	}
	cfg.Media.RTPPortRange = fmt.Sprintf("%d-%d", mediaRange, mediaRange+8)
	cfg.Media.PreviewFFmpeg = ffmpeg
	// Separate real ephemeral media listeners. The PS/RTP receive port is assigned
	// by Go-ZLM for each stream. Avoid all normal product service ports.
	rtsp, rtmp := port(), port()
	ini := fmt.Sprintf("[general]\nlisten_ip=127.0.0.1\n[http]\nsslport=0\n[rtsp]\nport=%d\nsslport=0\n[rtmp]\nport=%d\nsslport=0\n[rtc]\nport=0\ntcpPort=0\nsignalingPort=0\nsignalingSslPort=0\n[rtp_proxy]\nport=0\n[shell]\nport=0\n", rtsp, rtmp)
	if err := os.WriteFile(filepath.Join(cfg.ConfigDir, "zlm.ini"), []byte(ini), 0600); err != nil {
		t.Fatal(err)
	}
	if err := conf.WriteConfig(&cfg, cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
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
	}()
	client := &http.Client{Timeout: 20 * time.Second}
	base := "http://" + listener.Addr().String()
	call := func(t *testing.T, method, path string, body io.Reader, contentType string, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Server.HTTP.APISecret)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s %s: %d %s %v", method, path, resp.StatusCode, raw, err)
		}
		if out != nil {
			if err = json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	jcall := func(t *testing.T, method, path string, input, out any) {
		t.Helper()
		var body io.Reader
		if input != nil {
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(data)
		}
		call(t, method, path, body, "application/json", out)
	}
	poll := func(t *testing.T, desc string, fn func() bool) {
		t.Helper()
		until := time.Now().Add(12 * time.Second)
		for time.Now().Before(until) {
			if fn() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("timeout", desc)
	}
	var engine sms.EngineStatus
	jcall(t, "GET", "/media_engine", nil, &engine)
	if engine.Active != sms.EngineGoZLM || !engine.Online {
		t.Fatalf("not embedded Go-ZLM: %+v", engine)
	}
	const devID = "34010000001110009001"
	const chID = "34010000001320009001"
	var status gbsim.SessionState
	jcall(t, "PUT", "/simulator/config", map[string]string{"Device": devID, "Password": cfg.Sip.Password}, &status)
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	part, err := writer.CreateFormFile("video", filepath.Base(source))
	if err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(part, input)
	input.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	call(t, "POST", "/simulator/video", &upload, writer.FormDataContentType(), &status)
	jcall(t, "POST", "/simulator/channel", map[string]string{"Event": "ADD", "ID": chID, "Name": "H265 Release Fixture"}, &status)
	for _, signaling := range []string{"UDP", "TCP"} {
		t.Run(signaling, func(t *testing.T) {
			jcall(t, "PUT", "/simulator/transport", map[string]string{"Transport": signaling}, &status)
			jcall(t, "POST", "/simulator/start", nil, &status)
			defer jcall(t, "POST", "/simulator/stop", nil, &status)
			var device ipc.Device
			var channel ipc.Channel
			poll(t, "device and catalog", func() bool {
				var devices struct{ Items []ipc.Device }
				jcall(t, "GET", "/devices", nil, &devices)
				for _, d := range devices.Items {
					if d.DeviceID == devID && d.IsOnline {
						device = d
						break
					}
				}
				var channels struct{ Items []ipc.Channel }
				jcall(t, "GET", "/channels", nil, &channels)
				for _, c := range channels.Items {
					if c.ChannelID == chID && c.IsOnline {
						channel = c
						break
					}
				}
				return device.ID != "" && channel.ID != "" && device.Transport == strings.ToLower(signaling)
			})
			for _, mode := range []int{0, 1} {
				t.Run(fmt.Sprintf("RTP%d", mode), func(t *testing.T) {
					jcall(t, "PUT", "/devices/"+device.ID, map[string]any{"device_id": devID, "name": device.Name, "password": "", "stream_mode": mode}, nil)
					var updated ipc.Device
					jcall(t, "GET", "/devices/"+device.ID, nil, &updated)
					if int(updated.StreamMode) != mode || !updated.IsOnline {
						t.Fatalf("RTP mode not updated or offline: mode=%d online=%v", updated.StreamMode, updated.IsOnline)
					}
					var play struct {
						App, Stream string
						Items       []sms.StreamLiveAddr
					}
					jcall(t, "POST", "/channels/"+channel.ID+"/play?streamnumber=0", nil, &play)
					if play.App != "rtp" || len(play.Items) != 1 {
						t.Fatalf("not GB play: %s", play.App)
					}
					defer func() {
						jcall(t, "POST", "/channels/"+channel.ID+"/stop", nil, nil)
						poll(t, "stream stop", func() bool { jcall(t, "GET", "/simulator", nil, &status); return status.Streams == 0 })
					}()
					addr := play.Items[0]
					tests := []struct{ name, url, rtspTransport string }{{"RTSP/TCP", addr.RTSP, "tcp"}, {"RTSP/UDP", addr.RTSP, "udp"}, {"HTTP-FLV", addr.FLV, ""}, {"RTMP", addr.RTMP, ""}, {"HLS", addr.HLS, ""}}
					for _, tc := range tests {
						u, err := url.Parse(tc.url)
						if err != nil || u.Hostname() != "127.0.0.1" {
							t.Fatalf("unexpected %s playback address: %v", tc.name, err)
						}
					}
					type result struct {
						name   string
						frames int
						err    error
					}
					results := make(chan result, len(tests))
					for _, tc := range tests {
						go func() {
							decodeCtx, stop := context.WithTimeout(ctx, 30*time.Second)
							defer stop()
							args := []string{"-nostdin", "-v", "info", "-nostats", "-xerror", "-threads", "1"}
							if tc.rtspTransport != "" {
								args = append(args, "-rtsp_transport", tc.rtspTransport)
							}
							args = append(args, "-i", tc.url, "-map", "0:v:0", "-an", "-frames:v", "30", "-threads", "1", "-f", "framemd5", "-")
							cmd := exec.CommandContext(decodeCtx, ffmpeg, args...)
							var stderr bytes.Buffer
							cmd.Stderr = &stderr
							data, err := cmd.Output()
							frames := 0
							for _, line := range strings.Split(string(data), "\n") {
								if strings.Contains(line, ",") && !strings.HasPrefix(line, "#") {
									frames++
								}
							}
							if err != nil || frames != 30 || !strings.Contains(stderr.String(), "Video: "+codec) {
								err = fmt.Errorf("frame decode %d/30: %v (%s)", frames, err, strings.ReplaceAll(stderr.String(), tc.url, "[fixture URL]"))
							}
							results <- result{tc.name, frames, err}
						}()
					}
					for range tests {
						r := <-results
						if r.err != nil {
							t.Errorf("%s: %v", r.name, r.err)
						} else {
							t.Logf("%s %s %d decoded frames", r.name, codec, r.frames)
						}
					}
					jcall(t, "GET", "/simulator", nil, &status)
					network := "udp4"
					if mode == 1 {
						network = "tcp4"
					}
					lastFirstPacket := ""
					for _, line := range status.Log {
						if strings.Contains(line, "RTP 首包") {
							lastFirstPacket = line
						}
					}
					if !strings.Contains(lastFirstPacket, "RTP 首包 · "+network) {
						t.Errorf("unexpected actual RTP transport: %s", lastFirstPacket)
					}
					t.Logf("real simulator streams=%d, signal log:\n%s", status.Streams, strings.Join(status.Log, "\n"))
				})
			}
		})
	}
}
