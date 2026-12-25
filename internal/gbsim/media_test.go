package gbsim

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestAllowedMediaIP 验证模拟器接受对端地址和本机局域网地址，拒绝其他主机地址。
func TestAllowedMediaIP(t *testing.T) {
	peer := net.ParseIP("127.0.0.1")
	if !allowedMediaIP("127.0.0.1", peer) {
		t.Fatal("应接受 SIP 对端地址")
	}
	if allowedMediaIP("203.0.113.1", peer) || allowedMediaIP("", peer) || allowedMediaIP("not-an-ip", peer) {
		t.Fatal("应拒绝非本机或非法媒体地址")
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.IsLoopback() || n.IP.To4() == nil {
			continue
		}
		if !allowedMediaIP(n.IP.String(), peer) {
			t.Fatalf("应接受本机网卡地址 %s", n.IP)
		}
		return
	}
	t.Skip("未找到非回环 IPv4 网卡地址")
}

// Simulate a SIP peer, receive actual RTP datagrams, and check the PS and
// media dimensions. FFprobe is optional and never needed by the simulator.
func TestLiveStreams(t *testing.T) {
	testLive(t, nil, []string{"640x360", "320x180"}, false)
}
func testLive(t *testing.T, source *MP4, dims []string, playback bool) {
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	platform, media := listen(), listen()
	d, err := Start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetSource(source)
	read := func(c *net.UDPConn) ([]byte, *net.UDPAddr) {
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 8192)
		n, addr, err := c.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n], addr
	}
	reg, addr := read(platform)
	_, headers, _ := strings.Cut(string(reg), "\r\n")
	send := func(msg string) {
		if _, err := platform.WriteToUDP([]byte(msg), addr); err != nil {
			t.Fatal(err)
		}
	}
	send("SIP/2.0 200 OK\r\n" + headers)
	for k, dim := range dims {
		body := fmt.Sprintf("v=0\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=streamnumber:%d\r\ny=000000000%d\r\n", media.LocalAddr().(*net.UDPAddr).Port, k, k+1)
		if playback {
			body = strings.Replace(body, "s=Play\r\n", "s=Playback\r\n", 1)
			body = strings.Replace(body, "t=0 0\r\n", "t=1765000000 1765003600\r\n", 1)
		}
		var listener *net.TCPListener
		if source != nil && source.codec == "hevc" {
			var e error
			listener, e = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if e != nil {
				t.Fatal(e)
			}
			defer listener.Close()
			body = strings.Replace(body, fmt.Sprintf("%d RTP/AVP", media.LocalAddr().(*net.UDPAddr).Port), fmt.Sprintf("%d TCP/RTP/AVP", listener.Addr().(*net.TCPAddr).Port), 1)
			body += "a=setup:passive\r\n"
		}
		request := func(method, body string) {
			send(fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nCall-ID: play%d\r\nCSeq: 1 %s\r\nContent-Length: %d\r\n\r\n%s", method, k, method, len(body), body))
		}
		if playback && source.codec == "hevc" {
			body = strings.ReplaceAll(body, "\r\n", "\n")
		}
		request("INVITE", body)
		resp, _ := read(platform)
		if !bytes.HasPrefix(resp, []byte("SIP/2.0 200")) {
			t.Fatal(string(resp))
		}
		if playback && (!bytes.Contains(resp, []byte("s=Playback\r\n")) || !bytes.Contains(resp, []byte("t=1765000000 1765003600\r\n"))) {
			t.Fatal("playback SDP answer missing session or timing")
		}
		request("ACK", "")
		// A real live session on the same source must continue when the
		// independent playback dialog is closed.
		concurrentLive := playback && source.codec == "h264"
		liveRequest := func(method, body string) {
			send(fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nCall-ID: simultaneous-live\r\nCSeq: 1 %s\r\nContent-Length: %d\r\n\r\n%s", method, method, len(body), body))
		}
		if concurrentLive {
			liveBody := strings.Replace(body, "s=Playback", "s=Play", 1)
			liveBody = strings.Replace(liveBody, "t=1765000000 1765003600", "t=0 0", 1)
			liveBody = strings.Replace(liveBody, "y=0000000001", "y=0000000123", 1)
			liveRequest("INVITE", liveBody)
			reply, _ := read(platform)
			if !bytes.HasPrefix(reply, []byte("SIP/2.0 200")) {
				t.Fatalf("parallel live rejected: %s", reply)
			}
			liveRequest("ACK", "")
		}
		if playback {
			request("INFO", "PLAY RTSP/1.0\r\nCSeq: 1\r\nScale: 2.0\r\n")
			info, _ := read(platform)
			if !bytes.HasPrefix(info, []byte("SIP/2.0 501")) {
				t.Fatalf("INFO must be rejected: %s", info)
			}
		}
		readPacket := func() []byte { b, _ := read(media); return b }
		if listener != nil {
			listener.SetDeadline(time.Now().Add(4 * time.Second))
			client, e := listener.Accept()
			if e != nil {
				t.Fatal(e)
			}
			defer client.Close()
			readPacket = func() []byte {
				client.SetReadDeadline(time.Now().Add(3 * time.Second))
				var size uint16
				if err := binary.Read(client, binary.BigEndian, &size); err != nil {
					t.Fatal(err)
				}
				b := make([]byte, size)
				if _, err := io.ReadFull(client, b); err != nil {
					t.Fatal(err)
				}
				return b
			}
		}
		var ps bytes.Buffer
		var receivedPackets, receivedBytes uint64
		var lastSeq uint16
		var lastTime uint32
		var sawLive bool
		start := time.Now()
		duration := 1500 * time.Millisecond
		if playback {
			duration = 2500 * time.Millisecond
		}
		for frames := 0; ; {
			b := readPacket()
			if concurrentLive && len(b) >= 12 && binary.BigEndian.Uint32(b[8:]) == 123 {
				sawLive = true
				continue
			}
			if len(b) < 12 || binary.BigEndian.Uint32(b[8:]) != uint32(k+1) {
				continue
			}
			if b[1]&127 != 96 {
				t.Fatal("invalid payload type")
			}
			seq, stamp := binary.BigEndian.Uint16(b[2:]), binary.BigEndian.Uint32(b[4:])
			if playback && receivedPackets > 0 && (seq != lastSeq+1 || int32(stamp-lastTime) < 0) {
				t.Fatalf("replay RTP sequence/timestamp discontinuity: %d/%d -> %d/%d", lastSeq, lastTime, seq, stamp)
			}
			lastSeq, lastTime = seq, stamp
			receivedPackets++
			receivedBytes += uint64(len(b))
			ps.Write(b[12:])
			if b[1]&128 != 0 {
				frames++
				if frames >= 3 && (source == nil || time.Since(start) >= duration) {
					break
				}
			}
		}
		if source != nil && !bytes.Contains(ps.Bytes(), []byte{0, 0, 1, 0xbc}) {
			t.Fatal("missing program stream map")
		}
		stoppedByClose := playback && source.codec == "hevc"
		if stoppedByClose {
			d.Close()
			unregister, _ := read(platform)
			if !bytes.Contains(unregister, []byte("Expires: 0\r\n")) {
				t.Fatalf("expected unregister on stop: %s", unregister)
			}
		} else {
			request("BYE", "")
			read(platform)
		}
		if concurrentLive {
			if !sawLive || d.State().Streams != 1 {
				t.Fatal("parallel live did not remain active after replay BYE")
			}
			for {
				b := readPacket()
				if len(b) >= 12 && binary.BigEndian.Uint32(b[8:]) == 123 {
					break
				}
			}
			liveRequest("BYE", "")
			read(platform)
		}
		if !bytes.HasPrefix(ps.Bytes(), []byte{0, 0, 1, 0xba}) || d.State().Streams != 0 {
			t.Fatal("invalid PS or stream not closed")
		}
		dialog := traceDialog(fmt.Sprintf("play%d", k))
		var finalPackets, finalBytes uint64
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			for _, line := range d.State().Log {
				if !strings.Contains(line, "RTP 结束") || !strings.Contains(line, "dialog="+dialog) {
					continue
				}
				_, stats, _ := strings.Cut(line, "packets=")
				fmt.Sscanf(stats, "%d · bytes=%d", &finalPackets, &finalBytes)
			}
			if finalPackets > 0 {
				break
			}
		}
		if finalPackets < receivedPackets || finalBytes < receivedBytes {
			t.Fatalf("RTP diagnostic omitted actual received data: sent %d/%d, received %d/%d", finalPackets, finalBytes, receivedPackets, receivedBytes)
		}
		log := strings.Join(d.State().Log, "\n")
		endLog := "SIP ← BYE"
		if stoppedByClose {
			endLog = "模拟器已停止"
		}
		for _, want := range []string{"SIP ← INVITE", "SIP ← ACK", endLog, "RTP 已连接", "RTP 首包", "RTP 结束", "packets=", "bytes="} {
			if !strings.Contains(log, want) {
				t.Fatalf("missing RTP/SIP diagnostic %q: %s", want, log)
			}
		}
		if playback {
			path, err := exec.LookPath("ffmpeg")
			if err != nil {
				t.Fatal("ffmpeg required for replay decoding")
			}
			// The capture intentionally ends while the source is still
			// looping. Decode a bounded 25 frames (source contains 15)
			// before the capture's incomplete final PES, with strict errors.
			cmd := exec.CommandContext(t.Context(), path, "-v", "error", "-xerror", "-f", "mpeg", "-i", "pipe:0", "-an", "-frames:v", "25", "-f", "framemd5", "pipe:1")
			cmd.Stdin = bytes.NewReader(ps.Bytes())
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("loop replay decoding: %s %v", out, err)
			}
			frames := 0
			for _, line := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(line, "0,") {
					frames++
				}
			}
			if frames != 25 {
				t.Fatalf("expected 25 decoded frames extending beyond 15 source frames, got %d", frames)
			}

		}
		if path, err := exec.LookPath("ffprobe"); err == nil {
			cmd := exec.Command(path, "-v", "error", "-f", "mpeg", "-show_entries", "stream=width,height", "-of", "csv=p=0:s=x", "pipe:0")
			cmd.Stdin = &ps
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), dim) {
				t.Fatalf("want %s: %s %v", dim, out, err)
			}
		}
	}
}
