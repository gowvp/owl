package gbsim

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoricalSeekKeepsAudioSampleEnd(t *testing.T) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	remuxer := os.Getenv("OWL_SIM_FFMPEG")
	if remuxer == "" {
		remuxer = tool
	}
	for _, tail := range []bool{false, true} {
		name := "full-pes"
		if tail {
			name = "short-tail"
		}
		t.Run(name, func(t *testing.T) {
			file := os.Getenv("OWL_DTS_SOURCE")
			if tail || file == "" {
				file = filepath.Join(t.TempDir(), "seek.mp4")
				args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=25", "-f", "lavfi", "-i", "sine=frequency=880:sample_rate=8000", "-c:v", "libx264", "-bf", "0", "-g", "25", "-threads", "1"}
				if tail {
					// AAC encoder priming/padding varies by FFmpeg version.
					// Lossless ALAC preserves exactly eight 4096-sample frames
					// plus a 256-sample tail in the MP4, with video extending
					// beyond it so the actual PS pipeline emits the final PES.
					args = append(args, "-af", "atrim=end_sample=33024", "-t", "4.16", "-c:a", "alac")
				} else {
					args = append(args, "-t", "4", "-c:a", "aac")
				}
				if b, err := exec.CommandContext(t.Context(), tool, append(args, file)...).CombinedOutput(); err != nil {
					t.Fatalf("fixture %v %s", err, b)
				}
			}
			source, err := OpenMP4(remuxer, file)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			ctl := newPlaybackControl(90, 2)
			var audioEnd int64
			stage := 0
			stop := errors.New("verified two seeks")
			e := source.playHistorical(ctx, 0, ctl, func(ps []byte, rtp uint64) error {
				a := collectTestPES(t, ps, 0xc0)
				if len(a) == 0 {
					return nil
				}
				if len(a) != 1 {
					t.Fatal("expected single audio AU")
				}
				if a[0].dts < audioEnd {
					t.Fatalf("audio overlap after seek: previous sample end=%d next PES DTS=%d (ticks)", audioEnd, a[0].dts)
				}
				if rtp != uint64(a[0].dts) {
					t.Fatal("RTP timestamp changed independently")
				}
				audioEnd = a[0].dts + (int64(len(a[0].payload))*90000+7999)/8000
				switch stage {
				case 0:
					if tail && len(a[0].payload) >= 1024 {
						return nil
					}
					if tail {
						if len(a[0].payload) != 256 {
							t.Fatalf("fixture expected exactly 256 tail samples, got %d", len(a[0].payload))
						}
						t.Logf("seeking after short audio PES %d samples", len(a[0].payload))
					}
					stage++
					// A seek during PAUSE is a new PLAY; already sent samples must
					// still finish on the same stream time axis at 2x pacing.
					if e := ctl.apply(playbackCommand{pause: true}); e != nil {
						return e
					}
					return ctl.apply(playbackCommand{position: new(int64(20 * 90000))})
				case 1:
					stage++
					return ctl.apply(playbackCommand{position: new(int64(5 * 90000))})
				case 2:
					stage++
					return stop
				}
				return nil
			})
			if !errors.Is(e, stop) || stage != 3 {
				t.Fatalf("seek verification ended early stage=%d error=%v", stage, e)
			}
		})
	}
}
