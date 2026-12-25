package gbsim

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMP4Transcode(t *testing.T) {
	tool := os.Getenv("OWL_SIM_FFMPEG")
	if tool == "" {
		t.Skip("set OWL_SIM_FFMPEG to the minimal FFmpeg 4.4.6 executable")
	}
	file := filepath.Join(t.TempDir(), "转码样例.mp4")
	// System FFmpeg generates test input only. Playback/transcode uses the release helper.
	args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=352x288:rate=15",
		"-t", "1", "-c:v", "libx264", "-bf", "2", "-threads", "1", file}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %s %v", out, err)
	}
	for _, tc := range []struct {
		name      string
		transcode bool
	}{
		{name: "copy", transcode: false},
		{name: "transcode", transcode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, info := ProbeMP4(tool, file, tc.transcode)
			if m == nil || !info.Available || info.VideoCodec != "H264" {
				t.Fatalf("transcode=%v probe failed: %+v", tc.transcode, info)
			}
			if tc.transcode && (info.TranscodeEncoder == "" || !m.transcode || m.codec != "h264") {
				t.Fatalf("transcode not selected: info=%+v mp4=%+v", info, m)
			}
			if !tc.transcode && info.TranscodeEncoder != "" {
				t.Fatalf("copy mode should not select encoder: %+v", info)
			}
			testLive(t, m, []string{"352x288"}, false)
		})
	}
	path := filepath.Join(t.TempDir(), "simulator.toml")
	s, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddVideo(tool, file, "转码样例.mp4"); err != nil {
		t.Fatal(err)
	}
	id := s.Status().Sources[0].ID
	if err := s.SetSourceTranscode(tool, id, true); err != nil {
		t.Fatal(err)
	}
	st := s.Status()
	if len(st.Sources) != 1 || !st.Sources[0].Transcode || !st.Sources[0].Available || st.Sources[0].TranscodeEncoder == "" {
		t.Fatalf("file source transcode not applied: %+v", st.Sources)
	}
	s.Close()
	reopened, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if st = reopened.Status(); len(st.Sources) != 1 || !st.Sources[0].Transcode || st.Sources[0].TranscodeEncoder == "" {
		t.Fatalf("file source transcode not persisted: %+v", st.Sources)
	}
}

func TestMP4LiveStreams(t *testing.T) {
	tool := os.Getenv("OWL_SIM_FFMPEG")
	if tool == "" {
		t.Skip("set OWL_SIM_FFMPEG to the minimal FFmpeg 4.4.6 executable")
	}
	for _, codec := range []string{"libx264", "libx265"} {
		t.Run(codec, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "样例 01.mp4")
			if err := os.WriteFile(file, []byte("invalid"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenMP4(tool, file); err == nil {
				t.Fatal("invalid source accepted")
			}
			// System FFmpeg generates test input only. Playback uses the release helper.
			args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=352x288:rate=15", "-t", "1", "-c:v", codec, "-threads", "1"}
			if codec == "libx265" {
				args = append(args, "-x265-params", "pools=none:log-level=error")
			}
			if out, err := exec.Command("ffmpeg", append(args, file)...).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %s %v", out, err)
			}
			m, err := OpenMP4(tool, file)
			if err != nil {
				t.Fatal(err)
			}
			testLive(t, m, []string{"352x288"}, false)
			testLive(t, m, []string{"352x288"}, true)
		})
	}
}
