package gbsim

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseLiveURL(t *testing.T) {
	valid := []struct {
		raw, scheme string
	}{
		{"rtsp://127.0.0.1:8554/live", "rtsp"},
		{"rtmp://127.0.0.1/live/test", "rtmp"},
		{"udp://239.0.0.1:5000", "udp"},
	}
	for _, tt := range valid {
		target, err := parseLiveURL(tt.raw)
		if err != nil || target.scheme != tt.scheme {
			t.Fatalf("parseLiveURL(%q)=%+v,%v", tt.raw, target, err)
		}
	}
	for _, raw := range []string{"", "not-a-url", "http://127.0.0.1/a.mp4", "rtsp://", "udp://239.0.0.1", "https://example.com/live"} {
		if _, err := parseLiveURL(raw); err == nil {
			t.Fatalf("parseLiveURL(%q) should fail", raw)
		}
	}
}

func TestProgramMapStreams(t *testing.T) {
	videoOnly := programMapStreams([]psStream{{0x1b, 0xe0}})
	if len(videoOnly) != 20 || videoOnly[5] != 14 || !bytes.Equal(videoOnly, programMap(0x1b, 0xe0)) {
		t.Fatalf("video only PSM mismatch: %x", videoOnly)
	}
	both := programMapStreams([]psStream{{0x1b, 0xe0}, {0x0f, 0xc0}})
	if len(both) != 24 || both[5] != 18 || both[11] != 8 {
		t.Fatalf("audio+video PSM mismatch: %x", both)
	}
	if !bytes.Contains(both, []byte{0x0f, 0xc0, 0, 0}) {
		t.Fatalf("audio entry missing: %x", both)
	}
}

func TestPESPacket(t *testing.T) {
	const pts, dts = 90000, 87000
	p := pesPacket(0xe0, []byte{1, 2, 3}, pts, dts, true)
	if len(p) != 6+10+3+3 || p[3] != 0xe0 || p[7] != 0xc0 || p[8] != 10 {
		t.Fatalf("unexpected PES header: %x", p[:20])
	}
	if got := parseTimestamp(p[9:14]); got != pts {
		t.Fatalf("pts=%d want %d", got, pts)
	}
	if got := parseTimestamp(p[14:19]); got != dts {
		t.Fatalf("dts=%d want %d", got, dts)
	}
}

func tsPacket(pid int, pusi bool, payload []byte) []byte {
	pkt := make([]byte, tsPacketSize)
	pkt[0] = 0x47
	pkt[1] = byte(pid>>8) & 0x1f
	if pusi {
		pkt[1] |= 0x40
	}
	pkt[2] = byte(pid)
	// 用 adaptation field 填充短 PES，避免把 0xFF 混入 PES 负载。
	adapt := 183 - len(payload)
	if adapt >= 1 {
		pkt[3] = 0x30
		pkt[4] = byte(adapt)
		pkt[5] = 0
		for i := 6; i < 5+adapt; i++ {
			pkt[i] = 0xff
		}
		copy(pkt[5+adapt:], payload)
		return pkt
	}
	pkt[3] = 0x10
	copy(pkt[4:], payload)
	return pkt
}

func sectionPacket(pid int, section []byte) []byte {
	payload := append([]byte{0}, section...)
	return tsPacket(pid, true, payload)
}

func TestTSDemuxVideoAudio(t *testing.T) {
	const pmtPID, videoPID, audioPID = 0x100, 0x101, 0x102
	pat := []byte{0x00, 0xb0, 0x0d, 0x00, 0x01, 0xc1, 0x00, 0x00,
		0x00, 0x01, 0xe1, 0x00, 0, 0, 0, 0}
	pmt := []byte{0x02, 0xb0, 0x17, 0x00, 0x01, 0xc1, 0x00, 0x00,
		0xe1, 0x01, 0xf0, 0x00,
		0x1b, 0xe1, 0x01, 0xf0, 0x00,
		0x0f, 0xe1, 0x02, 0xf0, 0x00,
		0, 0, 0, 0}
	demux := newTSDemuxer()
	var video, audio []tsPES
	demux.onPES = func(pid int, p tsPES) error {
		if pid == videoPID {
			video = append(video, p)
		} else if pid == audioPID {
			audio = append(audio, p)
		}
		return nil
	}
	for _, pkt := range [][]byte{
		sectionPacket(0, pat),
		sectionPacket(pmtPID, pmt),
		tsPacket(videoPID, true, pesPacket(0xe0, []byte{0, 0, 0, 1, 9, 0xf0}, 90000, 0, false)),
		tsPacket(audioPID, true, pesPacket(0xc0, []byte{0xff, 0xf1, 0x50, 0x80}, 89910, 0, false)),
	} {
		if err := demux.feed(pkt); err != nil {
			t.Fatal(err)
		}
	}
	if !demux.havePMT || demux.videoType != 0x1b || demux.audioType != 0x0f {
		t.Fatalf("unexpected pmt: %+v", demux)
	}
	if len(audio) != 1 || audio[0].pts != 89910 || len(audio[0].payload) != 4 {
		t.Fatalf("unexpected audio: %+v", audio)
	}
	if len(video) != 1 || video[0].pts != 90000 || len(video[0].payload) != 6 {
		t.Fatalf("unexpected video: %+v", video)
	}
}

func TestPSMuxerWithAudio(t *testing.T) {
	codecs := codecInfo{video: 0x1b, videoName: "H264", audio: 0x0f, audioName: "AAC"}
	tl := &tsTimeline{}
	var packs [][]byte
	var stamps []uint64
	mux := newPSMuxer(codecs, tl, func(ps []byte, pts uint64) error {
		packs = append(packs, ps)
		stamps = append(stamps, pts)
		return nil
	})
	if err := mux.onAudio(tsPES{hasPTS: true, pts: 99000, payload: []byte{0xff, 0xf1, 0x50, 0x80}}); err != nil {
		t.Fatal(err)
	}
	if err := mux.onVideo(tsPES{hasPTS: true, pts: 90000, payload: []byte{0, 0, 0, 1, 9, 0xf0}}); err != nil {
		t.Fatal(err)
	}
	if len(packs) != 1 || stamps[0] != 90000 {
		t.Fatalf("unexpected packs=%d stamps=%v", len(packs), stamps)
	}
	ps := packs[0]
	if !bytes.HasPrefix(ps, []byte{0, 0, 1, 0xba}) || !bytes.Contains(ps, []byte{0, 0, 1, 0xbb}) {
		t.Fatalf("missing PS headers: %x", ps[:32])
	}
	if !bytes.Contains(ps, []byte{0x0f, 0xc0, 0, 0}) {
		t.Fatalf("missing audio stream in PSM: %x", ps)
	}
	if !bytes.Contains(ps, []byte{0, 0, 1, 0xe0}) || !bytes.Contains(ps, []byte{0, 0, 1, 0xc0}) {
		t.Fatalf("missing PES packets: %x", ps)
	}
}

func startUDPSender(t *testing.T, tool, target string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, tool, "-v", "error", "-re",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=1000:sample_rate=8000",
		"-t", "20", "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
		"-g", "10", "-x264-params", "keyint=10:min-keyint=10:scenecut=0:repeat-headers=1",
		"-c:a", "aac", "-f", "mpegts", target)
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func TestProbeLiveUDPInfo(t *testing.T) {
	systemTool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	simTool := os.Getenv("OWL_SIM_FFMPEG")
	if simTool == "" {
		simTool = systemTool
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	conn.Close()
	target := "udp://127.0.0.1:" + strconv.Itoa(port)
	stop := startUDPSender(t, systemTool, target)
	var live *Live
	var lastErr string
	available := false
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		probed, info := ProbeLive(simTool, target)
		if info.Available && probed != nil {
			if info.VideoCodec != "H264" || info.AudioCodec != "AAC" || info.Width != 320 || info.Height != 180 || info.SampleRate != 8000 {
				t.Fatalf("unexpected live probe info: %+v", info)
			}
			live, available = probed, true
			break
		}
		lastErr = info.Error
	}
	if !available {
		t.Fatalf("live probe did not become available: %s", lastErr)
	}
	if live.codecs.videoName != "H264" || live.codecs.audioName != "AAC" {
		t.Fatalf("unexpected live codecs: %+v", live.codecs)
	}
	stop()
	startUDPSender(t, systemTool, target)
	playCtx, cancelPlay := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancelPlay()
	frames := 0
	if err := live.play(playCtx, func(pack []byte, pts uint64) error {
		frames++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if frames < 5 {
		t.Fatalf("live play produced too few frames: %d", frames)
	}
}

func TestProbeLiveUDPTranscode(t *testing.T) {
	systemTool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	simTool := os.Getenv("OWL_SIM_FFMPEG")
	if simTool == "" {
		simTool = systemTool
	}
	if _, err := selectTranscodeEncoder(simTool); err != nil {
		t.Skipf("no H.264 encoder available: %v", err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	conn.Close()
	target := "udp://127.0.0.1:" + strconv.Itoa(port)
	stop := startUDPSender(t, systemTool, target)
	var live *Live
	var liveInfo ProbeInfo
	var lastErr string
	available := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		probed, info := ProbeLive(simTool, target, true)
		if info.Available && probed != nil {
			live, liveInfo, available = probed, info, true
			break
		}
		lastErr = info.Error
	}
	if !available {
		t.Fatalf("transcode probe did not become available: %s", lastErr)
	}
	if !live.transcode || live.codecs.videoName != "H264" || live.encoder.name == "" {
		t.Fatalf("unexpected transcode probe result: transcode=%v codecs=%+v encoder=%+v", live.transcode, live.codecs, live.encoder)
	}
	if liveInfo.TranscodeEncoder != live.encoder.name {
		t.Fatalf("unexpected transcode encoder info: info=%q live=%q", liveInfo.TranscodeEncoder, live.encoder.name)
	}
	t.Logf("selected transcoder: %s (hardware=%v)", live.encoder.name, live.encoder.hardware)
	stop()
	startUDPSender(t, systemTool, target)
	playCtx, cancelPlay := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancelPlay()
	frames := 0
	if err := live.play(playCtx, func(pack []byte, pts uint64) error {
		frames++
		return nil
	}); err != nil {
		t.Errorf("transcode play failed: %v", err)
	}
	if frames < 5 {
		t.Fatalf("transcode play produced too few frames: %d", frames)
	}
}

func TestSelectTranscodeEncoder(t *testing.T) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	enc, err := selectTranscodeEncoder(tool)
	if err != nil {
		t.Fatal(err)
	}
	if enc.name == "" || len(enc.args) < 3 || enc.args[0] != "-c:v" {
		t.Fatalf("unexpected encoder: %+v", enc)
	}
	if _, err := selectTranscodeEncoder(filepath.Join(t.TempDir(), "missing-ffmpeg")); err == nil {
		t.Fatal("missing ffmpeg should fail")
	}
}

func TestSessionLivePersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "simulator.toml")
	s, err := OpenSession(path, Config{Server: "127.0.0.1:15060", Platform: "34010000002000000001", Device: "34010000001110000001"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetLive("rtsp://user:test-secret@127.0.0.1:8554/live"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLive("http://127.0.0.1/a"); err == nil {
		t.Fatal("unsupported live URL accepted")
	}
	reopened, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	st := reopened.Status()
	if st.SourceType != SourceLive || st.StreamURL != "rtsp://user:test-secret@127.0.0.1:8554/live" {
		t.Fatalf("live source not persisted: %+v", st)
	}
	if !strings.Contains(st.Source, "直播流") || strings.Contains(st.Source, "test-secret") {
		t.Fatalf("live label should redact credentials: %q", st.Source)
	}
}
