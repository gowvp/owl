package gbsim

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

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
