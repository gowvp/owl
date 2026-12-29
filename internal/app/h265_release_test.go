package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/internal/gbsim"
	"github.com/gowvp/owl/pkg/gbs"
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
	audioProbe, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=codec_name", "-of", "default=nw=1:nk=1", source).Output()
	if err != nil {
		t.Fatal(err)
	}
	hasAudio := strings.TrimSpace(string(audioProbe)) != ""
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
	if os.Getenv("OWL_INFO_TEST") == "1" {
		cfg.Log.Level = "debug"
	}
	cfg.ConfigDir = filepath.Join(dir, "configs")
	cfg.ConfigPath = filepath.Join(cfg.ConfigDir, "config.toml")
	cfg.SimulatorFFmpeg = ffmpeg
	if helper := os.Getenv("OWL_SIM_FFMPEG"); helper != "" {
		cfg.SimulatorFFmpeg = helper
	}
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
	listenIP := "127.0.0.1"
	// Optional real-LAN regression: SIP still registers over loopback but
	// the media engine advertises a different, local, valid receiver IP.
	if mediaIP := os.Getenv("OWL_H265_TEST_MEDIA_IP"); mediaIP != "" {
		ip := net.ParseIP(mediaIP)
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			t.Fatal(err)
		}
		local := false
		for _, addr := range addrs {
			if a, ok := addr.(*net.IPNet); ok && a.IP.Equal(ip) {
				local = true
				break
			}
		}
		if ip == nil || ip.To4() == nil || ip.IsLoopback() || !local {
			t.Fatalf("OWL_H265_TEST_MEDIA_IP must be an assigned non-loopback local IPv4 address")
		}
		cfg.Media.SDPIP = mediaIP
		listenIP = "0.0.0.0" // ephemeral fixture media listeners must be reachable via both addresses
	}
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
	ini := fmt.Sprintf("[general]\nlisten_ip=%s\n[http]\nsslport=0\n[rtsp]\nport=%d\nsslport=0\n[rtmp]\nport=%d\nsslport=0\n[rtc]\nport=0\ntcpPort=0\nsignalingPort=0\nsignalingSslPort=0\n[rtp_proxy]\nport=0\n[shell]\nport=0\n", listenIP, rtsp, rtmp)
	if os.Getenv("OWL_INFO_TEST") == "1" {
		ini = strings.Replace(ini, "[rtp_proxy]\nport=0", "[rtp_proxy]\nport=0\ntimeoutSec=3", 1)
	}
	if err := os.WriteFile(filepath.Join(cfg.ConfigDir, "zlm.ini"), []byte(ini), 0600); err != nil {
		t.Fatal(err)
	}
	if err := conf.WriteConfig(&cfg, cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 240*time.Second)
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
				jcall(t, "GET", "/devices?size=100", nil, &devices)
				for _, d := range devices.Items {
					if d.DeviceID == devID && d.IsOnline {
						device = d
						break
					}
				}
				var channels struct{ Items []ipc.Channel }
				jcall(t, "GET", "/channels?size=100", nil, &channels)
				for _, c := range channels.Items {
					if c.ChannelID == chID && c.IsOnline {
						channel = c
						break
					}
				}
				return device.ID != "" && channel.ID != "" && device.Transport == strings.ToLower(signaling)
			})
			// RecordInfo returns independent five-minute pieces. Owl may merge
			// adjacent items for display; the progress counters must still
			// show the true number of device responses without gaps.
			t.Run("RecordInfo", func(t *testing.T) {
				start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local).Unix()
				end := start + 3600
				var result gbs.Records
				jcall(t, "POST", "/channels/"+channel.ID+"/records", map[string]any{"start_at": start, "end_at": end, "type": "time", "query_id": "sim-" + signaling}, &result)
				if result.Partial || result.Received != 12 || result.SumNum != 12 || len(result.Data) != 1 || len(result.Data[0].Items) != 1 || result.Data[0].Items[0].Start != start || result.Data[0].Items[0].End != end {
					t.Fatalf("unexpected recording range: %+v", result)
				}
				t.Logf("RecordInfo %s: received %d / %d, merged display covers complete hour", signaling, result.Received, result.SumNum)
			})
			t.Run("DownloadRTP2", func(t *testing.T) {
				start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local).Unix()
				jcall(t, "PUT", "/devices/"+device.ID, map[string]any{"device_id": devID, "name": device.Name, "password": "", "stream_mode": 2}, nil)
				var task gbs.DownloadTask
				jcall(t, "POST", "/channels/"+channel.ID+"/download", map[string]any{"start_at": start, "end_at": start + 10}, &task)
				deadline := time.Now().Add(25 * time.Second)
				for time.Now().Before(deadline) {
					jcall(t, "GET", "/channels/"+channel.ID+"/download", nil, &task)
					if task.State == gbs.DownloadStateCompleted || task.State == gbs.DownloadStateFailed || task.State == gbs.DownloadStateStopped {
						break
					}
					time.Sleep(200 * time.Millisecond)
				}
				if task.State != gbs.DownloadStateCompleted {
					t.Fatalf("download task: %+v", task)
				}
				var files struct{ Items []gbs.DownloadFile }
				jcall(t, "GET", "/channels/"+channel.ID+"/download/files", nil, &files)
				if len(files.Items) == 0 || files.Items[0].Size <= 0 {
					t.Fatalf("no archived media: %+v", files)
				}
				req, e := http.NewRequestWithContext(ctx, "GET", base+"/channels/"+channel.ID+"/download/files/"+url.PathEscape(files.Items[0].Name), nil)
				if e != nil {
					t.Fatal(e)
				}
				req.Header.Set("Authorization", "Bearer "+cfg.Server.HTTP.APISecret)
				resp, e := client.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				raw, e := io.ReadAll(resp.Body)
				resp.Body.Close()
				if e != nil || resp.StatusCode != 200 || int64(len(raw)) != files.Items[0].Size {
					t.Fatalf("download file %d %d %v", resp.StatusCode, len(raw), e)
				}
				decoded := filepath.Join(dir, "verified-download-"+signaling+".mp4")
				if e = os.WriteFile(decoded, raw, 0600); e != nil {
					t.Fatal(e)
				}
				out, e := exec.Command(ffmpeg, "-v", "error", "-xerror", "-i", decoded, "-map", "0:v:0", "-f", "framemd5", "-").CombinedOutput()
				if e != nil {
					t.Fatalf("decode archived mp4 %v %s", e, out)
				}
				frames := 0
				for _, l := range strings.Split(string(out), "\n") {
					if strings.Contains(l, ",") && !strings.HasPrefix(l, "#") {
						frames++
					}
				}
				if frames < 20 {
					t.Fatalf("only %d decoded archived frames", frames)
				}
				t.Logf("Download %s: archived %d bytes, %d decoded frames", signaling, len(raw), frames)
			})
			// Opt-in exact regression for zero-origin PCMA RTP; the user supplied
			// fixture previously failed before any INFO was sent.
			t.Run("PlaybackDTS", func(t *testing.T) {
				if os.Getenv("OWL_DTS_TEST") != "1" {
					t.Skip("set OWL_DTS_TEST=1")
				}
				for _, mode := range []int{0, 1, 2} {
					t.Run(fmt.Sprintf("RTP%d", mode), func(t *testing.T) {
						jcall(t, "PUT", "/devices/"+device.ID, map[string]any{"device_id": devID, "name": device.Name, "password": "", "stream_mode": mode}, nil)
						start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local).Unix()
						var play struct {
							App, Stream, Session string
							Items                []sms.StreamLiveAddr
						}
						jcall(t, "POST", "/channels/"+channel.ID+"/playback", map[string]any{"start_at": start, "end_at": start + 90}, &play)
						defer jcall(t, "POST", "/channels/"+channel.ID+"/stop", nil, nil)
						c, stop := context.WithTimeout(ctx, 12*time.Second)
						defer stop()
						out, e := exec.CommandContext(c, ffmpeg, "-v", "error", "-xerror", "-rtsp_transport", "tcp", "-analyzeduration", "1000000", "-probesize", "100000", "-i", play.Items[0].RTSP, "-map", "0:v:0", "-map", "0:a?", "-t", "5", "-f", "framemd5", "-").CombinedOutput()
						if e != nil {
							t.Fatalf("strict A/V decode: %v: %s", e, out)
						}
						counts := map[int]int{}
						last := map[int]int64{}
						for _, line := range strings.Split(string(out), "\n") {
							if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
								continue
							}
							parts := strings.Split(line, ",")
							if len(parts) != 6 {
								t.Fatalf("unexpected framemd5 output %q", line)
							}
							index, e := strconv.Atoi(strings.TrimSpace(parts[0]))
							if e != nil {
								t.Fatal(e)
							}
							dts, e := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
							if e != nil {
								t.Fatal(e)
							}
							// FFmpeg may reset the first audio timestamp when the
							// initial RTCP SR arrives (raw RTP remains strictly +160).
							// Do not permit later duplicates or any backward step.
							startupEqual := index == 1 && counts[index] == 1 && dts == 0 && last[index] == 0
							if counts[index] > 0 && (dts < last[index] || (dts == last[index] && !startupEqual)) {
								t.Fatalf("decoded DTS regressed track=%d %d->%d", index, last[index], dts)
							}
							counts[index]++
							last[index] = dts
						}
						if counts[0] < 40 || hasAudio && counts[1] < 150 || !hasAudio && counts[1] != 0 {
							t.Fatalf("insufficient actual decoded media %v", counts)
						}
						t.Logf("DTS %s/RTP%d: strict 5s video=%d audio=%d", signaling, mode, counts[0], counts[1])
					})
				}
			})
			t.Run("PlaybackINFO", func(t *testing.T) {
				if os.Getenv("OWL_INFO_TEST") != "1" {
					t.Skip("set OWL_INFO_TEST=1")
				}
				for _, mode := range []int{0, 1, 2} {
					t.Run(fmt.Sprintf("RTP%d", mode), func(t *testing.T) {
						jcall(t, "PUT", "/devices/"+device.ID, map[string]any{"device_id": devID, "name": device.Name, "password": "", "stream_mode": mode}, nil)
						start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local).Unix()
						var play struct {
							App, Stream, Session string
							Items                []sms.StreamLiveAddr
						}
						jcall(t, "POST", "/channels/"+channel.ID+"/playback", map[string]any{"start_at": start, "end_at": start + 90}, &play)
						if play.Session == "" || len(play.Items) != 1 {
							t.Fatal("missing playback session")
						}
						defer jcall(t, "POST", "/channels/"+channel.ID+"/stop", nil, nil)
						c, stop := context.WithCancel(ctx)
						defer stop()
						strictAV := os.Getenv("OWL_DTS_TEST") == "1"
						args := []string{"-v", "error", "-xerror", "-rtsp_transport", "tcp", "-analyzeduration", "1000000", "-probesize", "100000", "-i", play.Items[0].RTSP, "-map", "0:v:0"}
						if strictAV {
							args = append(args, "-map", "0:a?")
						} else {
							args = append(args, "-an")
						}
						args = append(args, "-f", "framemd5", "-")
						cmd := exec.CommandContext(c, ffmpeg, args...)
						pipe, e := cmd.StdoutPipe()
						if e != nil {
							t.Fatal(e)
						}
						var stderr bytes.Buffer
						cmd.Stderr = &stderr
						if e = cmd.Start(); e != nil {
							t.Fatal(e)
						}
						var frames, audio atomic.Int64
						var audioCmd *exec.Cmd
						var audioDone chan error
						if hasAudio && !strictAV {
							audioCmd = exec.CommandContext(c, ffmpeg, "-v", "error", "-xerror", "-rtsp_transport", "tcp", "-analyzeduration", "1000000", "-probesize", "100000", "-i", play.Items[0].RTSP, "-map", "0:a:0", "-vn", "-f", "s16le", "-")
							ap, e := audioCmd.StdoutPipe()
							if e != nil {
								t.Fatal(e)
							}
							if e = audioCmd.Start(); e != nil {
								t.Fatal(e)
							}
							audioDone = make(chan error, 1)
							go func() {
								buf := make([]byte, 4096)
								for {
									n, e := ap.Read(buf)
									audio.Add(int64(n))
									if e != nil {
										break
									}
								}
								audioDone <- audioCmd.Wait()
							}()
							defer func() { stop(); <-audioDone }()
						}
						done := make(chan error, 1)
						go func() {
							sc := bufio.NewScanner(pipe)
							for sc.Scan() {
								line := sc.Text()
								if strings.HasPrefix(line, "0,") {
									frames.Add(1)
								} else if strings.HasPrefix(line, "1,") {
									audio.Add(1)
								}
							}
							done <- cmd.Wait()
						}()
						defer func() {
							stop()
							e := <-done
							if strictAV && strings.Contains(stderr.String(), "Non-monotonic DTS") {
								t.Errorf("strict A/V decoder DTS regressed after INFO: %s", stderr.String())
							}
							if t.Failed() {
								t.Logf("decoder result=%v video=%d audio=%d error=%s", e, frames.Load(), audio.Load(), stderr.String())
							}
						}()
						poll(t, "first decoded frames", func() bool { return frames.Load() >= 15 && (!hasAudio || audio.Load() > 0) })
						before := frames.Load()
						control := func(action string, extra map[string]any) gbs.PlaybackControlState {
							t.Helper()
							in := map[string]any{"action": action, "session": play.Session}
							for k, v := range extra {
								in[k] = v
							}
							var result gbs.PlaybackControlState
							jcall(t, "POST", "/channels/"+channel.ID+"/playback/control", in, &result)
							if result.Stream != play.Stream || result.Session != play.Session {
								t.Fatalf("dialog changed: %+v", result)
							}
							return result
						}
						if r := control("pause", nil); !r.Paused {
							t.Fatal("not paused")
						}
						time.Sleep(2 * time.Second)
						stable := frames.Load()
						time.Sleep(4 * time.Second)
						if frames.Load() != stable {
							t.Fatalf("decoded frames did not stop: %d->%d", stable, frames.Load())
						}
						jcall(t, "GET", "/simulator", nil, &status)
						if status.Streams != 1 {
							t.Fatalf("paused source ended: %d", status.Streams)
						}
						if r := control("resume", nil); r.Paused {
							t.Fatal("still paused")
						}
						audioBefore := audio.Load()
						poll(t, "resume same decoder", func() bool { return frames.Load() >= stable+12 && (!hasAudio || audio.Load() > audioBefore) })
						pos := 20
						if r := control("seek", map[string]any{"position": pos}); r.Position == nil || *r.Position != int64(pos) {
							t.Fatal("seek not acknowledged")
						}
						prior := frames.Load()
						poll(t, "seek resumes same decoder", func() bool { return frames.Load() >= prior+12 })
						if r := control("speed", map[string]any{"speed": 2}); r.Speed != 2 {
							t.Fatal("2x not acknowledged")
						}
						prior = frames.Load()
						time.Sleep(2 * time.Second)
						delta := frames.Load() - prior
						if delta < 20 {
							t.Fatalf("insufficient resumed/2x media frames: %d", delta)
						}
						if strictAV {
							beforeSeek := frames.Load()
							audioBefore := audio.Load()
							if r := control("seek", map[string]any{"position": 5}); r.Position == nil || *r.Position != 5 {
								t.Fatal("backward seek not confirmed")
							}
							poll(t, "backward seek same decoder continues", func() bool { return frames.Load() >= beforeSeek+20 && (!hasAudio || audio.Load() > audioBefore) })
						}

						jcall(t, "GET", "/simulator", nil, &status)
						count := 0
						for _, l := range status.Log {
							if strings.Contains(l, "SIP ← INFO") {
								count++
							}
						}
						if count < 4 || status.Streams != 1 {
							t.Fatalf("missing real INFO or stream lost: INFO=%d streams=%d", count, status.Streams)
						}
						// Stale session and invalid seek must be non-200 and send no SIP.
						for _, in := range []map[string]any{{"session": "not-this-session", "action": "pause"}, {"session": play.Session, "action": "seek", "position": 90}} {
							b, _ := json.Marshal(in)
							req, e := http.NewRequestWithContext(ctx, "POST", base+"/channels/"+channel.ID+"/playback/control", bytes.NewReader(b))
							if e != nil {
								t.Fatal(e)
							}
							req.Header.Set("Authorization", "Bearer "+cfg.Server.HTTP.APISecret)
							req.Header.Set("Content-Type", "application/json")
							resp, e := client.Do(req)
							if e != nil {
								t.Fatal(e)
							}
							resp.Body.Close()
							if resp.StatusCode == 200 {
								t.Fatal("invalid control accepted")
							}
						}
						t.Logf("INFO %s/RTP%d: source single stream, initial=%d paused=%d final=%d audio=%d 2x delta=%d", signaling, mode, before, stable, frames.Load(), audio.Load(), delta)
					})
				}
			})
			t.Run("PlaybackRTP2", func(t *testing.T) {
				start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local).Unix()
				jcall(t, "PUT", "/devices/"+device.ID, map[string]any{"device_id": devID, "name": device.Name, "password": "", "stream_mode": 2}, nil)
				var play struct {
					App, Stream string
					Items       []sms.StreamLiveAddr
				}
				jcall(t, "POST", "/channels/"+channel.ID+"/playback", map[string]any{"start_at": start, "end_at": start + 12}, &play)
				if len(play.Items) != 1 {
					t.Fatal("no playback address")
				}
				// Allow the source to register, then decode actual remote frames.
				time.Sleep(300 * time.Millisecond)
				c, stop := context.WithTimeout(ctx, 10*time.Second)
				defer stop()
				out, e := exec.CommandContext(c, ffmpeg, "-v", "error", "-xerror", "-rtsp_transport", "tcp", "-i", play.Items[0].RTSP, "-map", "0:v:0", "-an", "-frames:v", "50", "-f", "framemd5", "-").CombinedOutput()
				if e != nil {
					t.Fatalf("history RTP2 decode: %v %s", e, out)
				}
				frames := 0
				for _, l := range strings.Split(string(out), "\n") {
					if strings.Contains(l, ",") && !strings.HasPrefix(l, "#") {
						frames++
					}
				}
				if frames != 50 {
					t.Fatalf("historical frames=%d", frames)
				}
				jcall(t, "POST", "/channels/"+channel.ID+"/stop", nil, nil)
				poll(t, "history stop", func() bool { jcall(t, "GET", "/simulator", nil, &status); return status.Streams == 0 })
				t.Logf("Playback RTP2 %s: %d decoded frames", signaling, frames)
			})
			t.Run("ConcurrentRTP2", func(t *testing.T) {
				// A second standalone simulator is a distinct registered device;
				// both mode-2 media descriptors must survive concurrently.
				secondID := "34020000001110009999"
				mediaSource, e := gbsim.OpenMP4(cfg.SimulatorFFmpeg, source)
				if e != nil {
					t.Fatal(e)
				}
				second, e := gbsim.Start(gbsim.Config{Server: fmt.Sprintf("127.0.0.1:%d", cfg.Sip.Port), Platform: cfg.Sip.ID, Device: secondID, Transport: signaling, Password: cfg.Sip.Password})
				if e != nil {
					t.Fatal(e)
				}
				defer second.Close()
				defer func() {
					if t.Failed() {
						t.Logf("second simulator log: %v", second.State().Log)
					}
				}()
				second.SetSource(mediaSource)
				var secondDevice ipc.Device
				var secondChannel ipc.Channel
				poll(t, "second registered catalog", func() bool {
					var devices struct{ Items []ipc.Device }
					jcall(t, "GET", "/devices?size=100", nil, &devices)
					for _, d := range devices.Items {
						if d.DeviceID == secondID && d.IsOnline {
							secondDevice = d
						}
					}
					var channels struct{ Items []ipc.Channel }
					jcall(t, "GET", "/channels?size=100", nil, &channels)
					for _, ch := range channels.Items {
						if ch.ChannelID == secondID[:10]+"1320000001" && ch.IsOnline {
							secondChannel = ch
						}
					}
					return secondDevice.ID != "" && secondChannel.ID != ""
				})
				for _, d := range []ipc.Device{device, secondDevice} {
					jcall(t, "PUT", "/devices/"+d.ID, map[string]any{"device_id": d.DeviceID, "name": d.Name, "password": "", "stream_mode": 2}, nil)
				}
				links := make([]string, 0, 2)
				for _, ch := range []ipc.Channel{channel, secondChannel} {
					var play struct{ Items []sms.StreamLiveAddr }
					jcall(t, "POST", "/channels/"+ch.ID+"/play?streamnumber=0", nil, &play)
					if len(play.Items) != 1 {
						t.Fatal("missing live URL")
					}
					links = append(links, play.Items[0].RTSP)
				}
				results := make(chan error, 2)
				for _, link := range links {
					go func() {
						c, stop := context.WithTimeout(ctx, 12*time.Second)
						defer stop()
						out, e := exec.CommandContext(c, ffmpeg, "-v", "error", "-xerror", "-rtsp_transport", "tcp", "-i", link, "-map", "0:v:0", "-an", "-frames:v", "50", "-f", "framemd5", "-").CombinedOutput()
						frames := 0
						for _, l := range strings.Split(string(out), "\n") {
							if strings.Contains(l, ",") && !strings.HasPrefix(l, "#") {
								frames++
							}
						}
						if e != nil || frames != 50 {
							results <- fmt.Errorf("concurrent RTP2 frames=%d %v %s", frames, e, out)
							return
						}
						results <- nil
					}()
				}
				for range links {
					if e := <-results; e != nil {
						t.Error(e)
					}
				}
				for _, ch := range []ipc.Channel{channel, secondChannel} {
					jcall(t, "POST", "/channels/"+ch.ID+"/stop", nil, nil)
				}
				poll(t, "both independent streams stopped", func() bool {
					jcall(t, "GET", "/simulator", nil, &status)
					return status.Streams == 0 && second.State().Streams == 0
				})
				t.Log("Concurrent mode2: both devices decoded 50 frames, both streams stopped")
			})
			for _, mode := range []int{0, 1, 2} {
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
							// FLV/RTMP probing defaults are unsuitable for some
							// low bitrate, video-only HEVC live streams. Use a
							// bounded probe and verify actual decoding, not just
							// stream registration. The raw tag gate below also
							// checks that no bogus audio track is advertised.
							if tc.name == "HTTP-FLV" || tc.name == "RTMP" {
								args = append(args, "-analyzeduration", "1000000", "-probesize", "100000")
							}
							args = append(args, "-i", tc.url, "-map", "0:v:0", "-an", "-frames:v", "50", "-threads", "1", "-f", "framemd5", "-")
							checkAudio := hasAudio
							audioFile := filepath.Join(dir, fmt.Sprintf("decoded-%s-%d-%s.pcm", signaling, mode, strings.ReplaceAll(tc.name, "/", "-")))
							if checkAudio {
								args = append(args, "-map", "0:a:0", "-vn", "-frames:a", "40", "-c:a", "pcm_s16le", "-f", "s16le", "-y", audioFile)
							}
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
							if err != nil || frames != 50 || !strings.Contains(stderr.String(), "Video: "+codec) {
								err = fmt.Errorf("frame decode %d/50: %v (%s)", frames, err, strings.ReplaceAll(stderr.String(), tc.url, "[fixture URL]"))
							}
							if err == nil && checkAudio {
								samples, e := os.ReadFile(audioFile)
								pcma := false
								for line := range strings.SplitSeq(stderr.String(), "\n") {
									if strings.Contains(line, "Audio: pcm_alaw") && strings.Contains(line, "8000 Hz, mono") {
										pcma = true
										break
									}
								}
								if e != nil || len(samples) < 4000 || !pcma {
									err = fmt.Errorf("PCMA audio decode failed: %d bytes %v (%s)", len(samples), e, strings.ReplaceAll(stderr.String(), tc.url, "[fixture URL]"))
								}
								if err == nil {
									nonzero := 0
									for i := 0; i+1 < len(samples); i += 2 {
										if binary.LittleEndian.Uint16(samples[i:i+2]) != 0 {
											nonzero++
										}
									}
									if nonzero < len(samples)/4 {
										err = fmt.Errorf("decoded audio was effectively silent")
									}
								}
							}
							results <- result{tc.name, frames, err}
						}()
					}
					for range tests {
						r := <-results
						if r.err != nil {
							t.Errorf("%s: %v", r.name, r.err)
						} else {
							t.Logf("%s %s %d decoded frames; PCMA decode=%v", r.name, codec, r.frames, hasAudio)
						}
					}
					if codec == "hevc" && !hasAudio {
						inspectOwlHEVCFLV(t, ctx, addr.FLV)
					}
					jcall(t, "GET", "/simulator", nil, &status)
					network := "udp4"
					if mode != 0 {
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

// inspectOwlHEVCFLV independently checks actual live transport data after
// the five decoders terminate. The simulator copies only the selected video
// track; no silent or falsely advertised audio track should appear.
func inspectOwlHEVCFLV(t *testing.T, parent context.Context, rawURL string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal("raw FLV request creation failed")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("raw FLV request failed: %v", strings.ReplaceAll(err.Error(), rawURL, "[fixture URL]"))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("raw FLV HTTP %d", resp.StatusCode)
	}
	reader := io.LimitReader(resp.Body, 8<<20)
	var header [13]byte
	if _, err = io.ReadFull(reader, header[:]); err != nil {
		t.Fatalf("raw FLV header: %v", err)
	}
	if string(header[:3]) != "FLV" || header[3] != 1 || header[4] != 1 || binary.BigEndian.Uint32(header[5:9]) != 9 || binary.BigEndian.Uint32(header[9:13]) != 0 {
		t.Fatalf("invalid video-only FLV header: %x", header)
	}
	var seq, key, frames, advanced int
	var previous uint32
	for frames < 50 || key == 0 {
		var tag [11]byte
		if _, err = io.ReadFull(reader, tag[:]); err != nil {
			t.Fatalf("raw FLV tags: %v frames=%d", err, frames)
		}
		n := int(tag[1])<<16 | int(tag[2])<<8 | int(tag[3])
		if n < 1 || n > 2<<20 {
			t.Fatalf("invalid raw FLV tag length %d", n)
		}
		data := make([]byte, n)
		if _, err = io.ReadFull(reader, data); err != nil {
			t.Fatalf("raw FLV tag payload: %v", err)
		}
		var size [4]byte
		if _, err = io.ReadFull(reader, size[:]); err != nil || binary.BigEndian.Uint32(size[:]) != uint32(n+11) {
			t.Fatalf("raw FLV incorrect previous tag size: %v", err)
		}
		switch tag[0] {
		case 8:
			t.Fatal("video-only simulator falsely emitted an audio tag")
		case 18:
			if bytes.Contains(data, []byte("audiocodecid")) {
				t.Fatal("video-only metadata advertises an audio codec")
			}
		case 9:
			if n < 6 || data[0]&0x80 == 0 || string(data[1:5]) != "hvc1" {
				t.Fatal("FLV video tag not Enhanced HEVC")
			}
			switch data[0] & 0x0f {
			case 0:
				if n < 28 || data[5] != 1 {
					t.Fatal("missing HEVC configuration record")
				}
				seq++
			case 1, 3:
				if seq == 0 {
					t.Fatal("HEVC coded frames precede sequence header")
				}
				ts := uint32(tag[7])<<24 | uint32(tag[4])<<16 | uint32(tag[5])<<8 | uint32(tag[6])
				if frames > 0 {
					if ts < previous {
						t.Fatalf("FLV DTS regressed: %d -> %d", previous, ts)
					}
					if ts > previous {
						advanced++
					}
				}
				previous = ts
				frames++
				if (data[0]>>4)&7 == 1 {
					key++
				}
			}
		}
	}
	if advanced == 0 {
		t.Fatal("FLV DTS never advanced")
	}
	t.Logf("raw HTTP-FLV: video-only Enhanced HEVC, sequence=%d key=%d frames=%d DTS advancing=%d", seq, key, frames, advanced)
}
