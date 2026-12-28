package gbsim

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type observedPES struct {
	pts, dts int64
	payload  []byte
}

func decodeTestClock(b []byte) int64 {
	return int64(b[0]&0xe)<<29 | int64(b[1])<<22 | int64(b[2]&0xfe)<<14 | int64(b[3])<<7 | int64(b[4])>>1
}
func collectTestPES(t *testing.T, data []byte, sid byte) []observedPES {
	t.Helper()
	var result []observedPES
	for len(data) >= 6 {
		if !bytes.HasPrefix(data, []byte{0, 0, 1}) {
			t.Fatal("invalid PS start code")
		}
		if data[3] == 0xba {
			if len(data) < 14 {
				t.Fatal("short pack")
			}
			data = data[14+int(data[13]&7):]
			continue
		}
		size := 6 + int(binary.BigEndian.Uint16(data[4:6]))
		if size > len(data) {
			t.Fatal("truncated PS")
		}
		if data[3] == sid {
			if size < 9 {
				t.Fatal("short PES")
			}
			hdr := 9 + int(data[8])
			if hdr > size {
				t.Fatal("invalid PES header")
			}
			if data[7]&0x80 != 0 && hdr >= 14 {
				p := observedPES{pts: decodeTestClock(data[9:14])}
				p.dts = p.pts
				if data[7]&0x40 != 0 && hdr >= 19 {
					p.dts = decodeTestClock(data[14:19])
				}
				p.payload = append(p.payload, data[hdr:size]...)
				result = append(result, p)
			} else if len(result) > 0 {
				result[len(result)-1].payload = append(result[len(result)-1].payload, data[hdr:size]...)
			}
		}
		data = data[size:]
	}
	return result
}

func TestMP4TimestampedAudioAndVideo(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	tool := os.Getenv("OWL_SIM_FFMPEG")
	if tool == "" {
		tool = ffmpeg
	}
	for _, tc := range []struct {
		name, codec, rate string
		audio             bool
	}{
		{"avc15_audio", "libx264", "15", true},
		{"hevc25_audio", "libx265", "25", true},
		{"avc25_silent", "libx264", "25", false},
		{"large_au1_audio", "libx264", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "fixture.mp4")
			size := "320x240"
			if tc.name == "large_au1_audio" {
				size = "1280x720"
			}
			args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=" + size + ":rate=" + tc.rate}
			if tc.audio {
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=880:sample_rate=44100")
			}
			args = append(args, "-t", "1", "-c:v", tc.codec, "-bf", "2", "-g", tc.rate, "-threads", "1")
			if tc.name == "large_au1_audio" {
				args = append(args, "-crf", "0", "-preset", "ultrafast")
			}
			if tc.codec == "libx265" {
				args = append(args, "-x265-params", "pools=none:log-level=error")
			}
			if tc.audio {
				args = append(args, "-c:a", "aac")
			}
			if out, err := exec.CommandContext(t.Context(), ffmpeg, append(args, file)...).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v %s", err, out)
			}
			src, err := exec.CommandContext(t.Context(), ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time,dts_time", "-of", "csv=p=0", file).Output()
			if err != nil {
				t.Fatal(err)
			}
			var expected []observedPES
			for line := range strings.SplitSeq(strings.TrimSpace(string(src)), "\n") {
				vals := strings.Split(line, ",")
				if len(vals) < 2 {
					t.Fatal(line)
				}
				p, e1 := strconv.ParseFloat(vals[0], 64)
				d, e2 := strconv.ParseFloat(vals[1], 64)
				if e1 != nil || e2 != nil {
					t.Fatal(line)
				}
				expected = append(expected, observedPES{pts: int64(math.Round(p * 90000)), dts: int64(math.Round(d * 90000))})
			}
			m, err := OpenMP4(tool, file)
			if err != nil {
				t.Fatal(err)
			}
			if m.audio != tc.audio {
				t.Fatalf("PMT audio=%v want %v", m.audio, tc.audio)
			}
			stop := errors.New("enough")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var capture bytes.Buffer
			start := time.Now()
			var lastRTP uint64
			err = m.play(ctx, func(ps []byte, rtp uint64) error {
				if rtp < lastRTP {
					t.Fatalf("RTP DTS regressed: %d < %d", rtp, lastRTP)
				}
				lastRTP = rtp
				capture.Write(ps)
				if time.Since(start) > 2300*time.Millisecond {
					return stop
				}
				return nil
			})
			if !errors.Is(err, stop) {
				t.Fatalf("play: %v", err)
			}
			video := collectTestPES(t, capture.Bytes(), 0xe0)
			if tc.name == "large_au1_audio" && (len(video) == 0 || len(video[0].payload) < 65536) {
				t.Fatal("fixture did not exercise zero-length TS PES and split PS PES")
			}
			if len(video) < 2*len(expected) {
				t.Fatalf("video timestamps missing: want >=%d, got %d", 2*len(expected), len(video))
			}
			for loop := range 2 {
				offset := video[loop*len(expected)].dts - expected[0].dts
				for i, p := range expected {
					got := video[loop*len(expected)+i]
					if got.dts != p.dts+offset || got.pts != p.pts+offset {
						t.Fatalf("loop %d frame %d: got pts/dts %d/%d expected %d/%d", loop, i, got.pts, got.dts, p.pts+offset, p.dts+offset)
					}
				}
			}
			// PS PSM must identify the actual video and audio stream types.
			mapAt := bytes.Index(capture.Bytes(), []byte{0, 0, 1, 0xbc})
			if mapAt < 0 {
				t.Fatal("missing PSM")
			}
			psm := capture.Bytes()[mapAt:]
			mapSize := 6 + int(binary.BigEndian.Uint16(psm[4:6]))
			psm = psm[:mapSize]
			if bytes.Contains(psm, []byte{0x90, 0xc0, 0, 0}) != tc.audio {
				t.Fatal("PCMA PSM mismatch")
			}
			videoType := byte(0x1b)
			if tc.codec == "libx265" {
				videoType = 0x24
			}
			if !bytes.Contains(psm, []byte{videoType, 0xe0, 0, 0}) {
				t.Fatal("video PSM mismatch")
			}
			// Independent FFmpeg decoder must produce the identical source pixels.
			decode := func(input []byte, filename string) []string {
				t.Helper()
				args := []string{"-v", "error", "-xerror"}
				if input != nil {
					args = append(args, "-f", "mpeg", "-i", "pipe:0")
				} else {
					args = append(args, "-i", filename)
				}
				args = append(args, "-an", "-frames:v", strconv.Itoa(len(expected)), "-f", "framemd5", "pipe:1")
				cmd := exec.CommandContext(t.Context(), ffmpeg, args...)
				cmd.Stdin = bytes.NewReader(input)
				raw, e := cmd.Output()
				if e != nil {
					t.Fatalf("decode: %v", e)
				}
				var hashes []string
				for line := range strings.SplitSeq(string(raw), "\n") {
					if strings.HasPrefix(line, "0,") {
						parts := strings.Split(line, ",")
						hashes = append(hashes, strings.TrimSpace(parts[len(parts)-1]))
					}
				}
				return hashes
			}
			gotHashes, wantHashes := decode(capture.Bytes(), ""), decode(nil, file)
			if len(gotHashes) != len(expected) || !slices.Equal(gotHashes, wantHashes) {
				t.Fatalf("decoded video hash mismatch %d/%d", len(gotHashes), len(wantHashes))
			}
			audio := collectTestPES(t, capture.Bytes(), 0xc0)
			if !tc.audio {
				if len(audio) != 0 {
					t.Fatal("unexpected audio")
				}
				return
			}
			if len(audio) == 0 {
				t.Fatal("source audio was discarded")
			}
			var gotAudio []byte
			for _, p := range audio {
				gotAudio = append(gotAudio, p.payload...)
			}
			reference, err := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-i", file, "-map", "0:a:0", "-c:a", "pcm_alaw", "-ar", "8000", "-ac", "1", "-f", "alaw", "pipe:1").Output()
			if err != nil {
				t.Fatal(err)
			}
			if len(gotAudio) < 8000 || len(reference) < 7500 || !bytes.Equal(gotAudio[:7500], reference[:7500]) {
				t.Fatalf("audio content mismatch: received=%d reference=%d", len(gotAudio), len(reference))
			}
		})
	}
}
