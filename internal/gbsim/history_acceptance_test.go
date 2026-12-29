package gbsim

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHistoricalControlsAndDownload(t *testing.T) {
	tool := os.Getenv("OWL_SIM_FFMPEG")
	if tool == "" {
		t.Skip("set OWL_SIM_FFMPEG to the minimal release FFmpeg")
	}
	for _, codec := range []string{"libx264", "libx265"} {
		t.Run(codec, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "history.mp4")
			args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=15", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000", "-t", "3", "-c:v", codec, "-threads", "1", "-g", "15", "-bf", "0", "-c:a", "aac"}
			if codec == "libx265" {
				args = append(args, "-x265-params", "pools=none:log-level=error:keyint=15:min-keyint=15:scenecut=0")
			}
			if out, e := exec.Command("ffmpeg", append(args, file)...).CombinedOutput(); e != nil {
				t.Fatalf("fixture: %v %s", e, out)
			}
			source, e := OpenMP4(tool, file)
			if e != nil {
				t.Fatal(e)
			}
			if !source.audio || source.duration < 2800*time.Millisecond {
				t.Fatalf("source %+v", source)
			}
			platform, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if e != nil {
				t.Fatal(e)
			}
			defer platform.Close()
			d, e := start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"}, nil, source)
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			readSip := func() (string, *net.UDPAddr) {
				t.Helper()
				platform.SetReadDeadline(time.Now().Add(4 * time.Second))
				buf := make([]byte, 8192)
				n, a, e := platform.ReadFromUDP(buf)
				if e != nil {
					t.Fatal(e)
				}
				return string(buf[:n]), a
			}
			reg, addr := readSip()
			_, header, _ := strings.Cut(reg, "\r\n")
			send := func(msg string) {
				t.Helper()
				if _, e := platform.WriteToUDP([]byte(msg), addr); e != nil {
					t.Fatal(e)
				}
			}
			send("SIP/2.0 200 OK\r\n" + header)
			seq := 1
			req := func(method, id, body string) {
				seq++
				send(fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nFrom: <sip:34010000002000000001@127.0.0.1>;tag=platform\r\nTo: <sip:34010000001320000001@127.0.0.1>\r\nCall-ID: %s\r\nCSeq: %d %s\r\nContent-Length: %d\r\n\r\n%s", method, id, seq, method, len(body), body))
			}
			expect := func(code int) {
				t.Helper()
				resp, _ := readSip()
				if !strings.HasPrefix(resp, fmt.Sprintf("SIP/2.0 %d", code)) {
					t.Fatalf("want %d got %s", code, resp)
				}
			}
			open := func(id, kind string, duration int) net.Conn {
				t.Helper()
				body := fmt.Sprintf("v=0\r\ns=%s\r\nc=IN IP4 127.0.0.1\r\nt=1765000200 %d\r\nm=video 9 TCP/RTP/AVP 96\r\na=setup:active\r\ny=1000000001\r\n", kind, 1765000200+duration)
				if kind == "Download" {
					body += "a=downloadspeed:2\r\n"
				}
				req("INVITE", id, body)
				resp, _ := readSip()
				if !strings.HasPrefix(resp, "SIP/2.0 200") {
					t.Fatal(resp)
				}
				var port string
				for line := range strings.SplitSeq(resp, "\r\n") {
					if strings.HasPrefix(line, "m=video ") {
						port = strings.Fields(line)[1]
					}
				}
				conn, e := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", port), time.Second)
				if e != nil {
					t.Fatal(e)
				}
				req("ACK", id, "")
				return conn
			}
			packet := func(conn net.Conn, timeout time.Duration) ([]byte, error) {
				conn.SetReadDeadline(time.Now().Add(timeout))
				var n uint16
				if e := binary.Read(conn, binary.BigEndian, &n); e != nil {
					return nil, e
				}
				buf := make([]byte, n)
				_, e := io.ReadFull(conn, buf)
				return buf, e
			}
			var lastStamp, firstStamp uint32
			var newSample bool
			var lastSeq uint16
			var received bool
			var ps bytes.Buffer
			readUnits := func(conn net.Conn, count int) {
				t.Helper()
				for count > 0 {
					b, e := packet(conn, 3*time.Second)
					if e != nil {
						t.Fatal(e)
					}
					if len(b) < 12 {
						t.Fatal("short RTP")
					}
					stamp, seq := binary.BigEndian.Uint32(b[4:]), binary.BigEndian.Uint16(b[2:])
					if received && (int32(stamp-lastStamp) < 0 || seq != lastSeq+1) {
						t.Fatalf("discontinuous RTP %d/%d => %d/%d", lastStamp, lastSeq, stamp, seq)
					}
					if newSample {
						firstStamp = stamp
						newSample = false
					}
					lastStamp, lastSeq, received = stamp, seq, true
					ps.Write(b[12:])
					if b[1]&128 != 0 {
						count--
					}
				}
			}
			conn := open("history", "Playback", 8)
			defer conn.Close()
			readUnits(conn, 10)
			req("INFO", "history", "PAUSE RTSP/1.0\r\nCSeq: 1\r\nPauseTime: now\r\n")
			expect(200)
			// Drain packets that were already in flight, then require a quiet window.
			for {
				b, e := packet(conn, 120*time.Millisecond)
				if e != nil {
					break
				}
				lastStamp, lastSeq = binary.BigEndian.Uint32(b[4:]), binary.BigEndian.Uint16(b[2:])
				ps.Write(b[12:])
			}
			if _, e := packet(conn, 350*time.Millisecond); e == nil {
				t.Fatal("pause did not stop media")
			}
			req("INFO", "history", "PLAY RTSP/1.0\r\nCSeq: 2\r\nRange: npt=9-\r\n")
			expect(400)
			req("INFO", "history", "PLAY RTSP/1.0\r\nRange: npt=-1-\r\n")
			expect(400)
			ps.Reset()
			req("INFO", "history", "PLAY RTSP/1.0\r\nCSeq: 3\r\nRange: npt=2-\r\nScale: 2.0\r\n")
			expect(200)
			newSample = true
			start := time.Now()
			readUnits(conn, 25)
			t.Logf("25 access units after seek at 2x in %v", time.Since(start))
			mediaSeconds := float64(lastStamp-firstStamp) / 90000
			speed := mediaSeconds / time.Since(start).Seconds()
			if speed < 1.4 || speed > 2.5 {
				t.Fatalf("expected ~2x media pacing, got %.2f (%.3f s media)", speed, mediaSeconds)
			}
			t.Logf("measured media/wall speed %.2fx", speed)
			firstFrameHash := func(args []string, data []byte) string {
				t.Helper()
				cmd := exec.Command("ffmpeg", append(args, "-an", "-frames:v", "1", "-f", "framemd5", "pipe:1")...)
				if data != nil {
					cmd.Stdin = bytes.NewReader(data)
				}
				out, e := cmd.CombinedOutput()
				if e != nil {
					t.Fatalf("seek decode: %v %s", e, out)
				}
				for line := range strings.SplitSeq(string(out), "\n") {
					if strings.HasPrefix(line, "0,") {
						fields := strings.Split(line, ",")
						return strings.TrimSpace(fields[len(fields)-1])
					}
				}
				t.Fatalf("missing decoded frame: %s", out)
				return ""
			}
			got := firstFrameHash([]string{"-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0"}, ps.Bytes())
			want := firstFrameHash([]string{"-v", "error", "-ss", "2", "-i", file}, nil)
			if got != want {
				t.Fatalf("seek chose wrong source frame: got %s want %s", got, want)
			}
			req("BYE", "history", "")
			expect(200)
			conn.Close()
			// Finite source download over passive TCP. End of media must produce
			// MediaStatus and an in-dialog BYE, and decode actual picture/audio.
			received = false
			ps.Reset()
			conn = open("download", "Download", 4)
			defer conn.Close()
			frames := 0
			downloadStarted := time.Now()
			for {
				b, e := packet(conn, 6*time.Second)
				if e != nil {
					if e != io.EOF {
						t.Fatalf("download didn't terminate: %v", e)
					}
					break
				}
				if len(b) < 12 {
					t.Fatal("short download packet")
				}
				stamp, seq := binary.BigEndian.Uint32(b[4:]), binary.BigEndian.Uint16(b[2:])
				if received && (int32(stamp-lastStamp) < 0 || seq != lastSeq+1) {
					t.Fatal("download clock discontinuity")
				}
				lastStamp, lastSeq, received = stamp, seq, true
				ps.Write(b[12:])
				if b[1]&128 != 0 {
					frames++
				}
			}
			downloadElapsed := time.Since(downloadStarted)
			if downloadElapsed > 3300*time.Millisecond || downloadElapsed < 1300*time.Millisecond {
				t.Fatalf("4s download requested 2x took %v", downloadElapsed)
			}
			t.Logf("4s download requested 2x took %v", downloadElapsed)
			gotStatus, gotBye := false, false
			for range 2 {
				msg, _ := readSip()
				if strings.HasPrefix(msg, "MESSAGE ") && strings.Contains(msg, "<CmdType>MediaStatus</CmdType>") && strings.Contains(msg, "<NotifyType>121</NotifyType>") {
					gotStatus = true
				}
				if strings.HasPrefix(msg, "BYE ") && strings.Contains(msg, "Call-ID: download\r\n") {
					gotBye = true
				}
			}
			if !gotStatus || !gotBye || frames < 60 || d.State().Streams != 0 {
				t.Fatalf("completion status=%t bye=%t units=%d streams=%d", gotStatus, gotBye, frames, d.State().Streams)
			}
			cmd := exec.Command("ffmpeg", "-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0", "-map", "0:v:0", "-map", "0:a:0", "-f", "framemd5", "pipe:1")
			cmd.Stdin = bytes.NewReader(ps.Bytes())
			out, e := cmd.CombinedOutput()
			if e != nil {
				t.Fatalf("download decoding: %v %s", e, out)
			}
			video, audio := 0, 0
			for line := range strings.SplitSeq(string(out), "\n") {
				if strings.HasPrefix(line, "0,") {
					video++
				}
				if strings.HasPrefix(line, "1,") {
					audio++
				}
			}
			if video < 55 || audio == 0 {
				t.Fatalf("decoded video=%d audio=%d output=%s", video, audio, strconv.Quote(string(out[:min(len(out), 256)])))
			}
			t.Logf("finite download decoded %d video frames and %d audio units", video, audio)
		})
	}
}
