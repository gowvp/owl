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

// Simulate a SIP peer, receive actual RTP datagrams, and check the PS and
// media dimensions. FFprobe is optional and never needed by the simulator.
func TestLiveStreams(t *testing.T) {
	testLive(t, nil, []string{"640x360", "320x180"})
}
func testLive(t *testing.T, source *MP4, dims []string) {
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
		request("INVITE", body)
		resp, _ := read(platform)
		if !bytes.HasPrefix(resp, []byte("SIP/2.0 200")) {
			t.Fatal(string(resp))
		}
		request("ACK", "")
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
		start := time.Now()
		for frames := 0; frames < 3 || (source != nil && time.Since(start) < 1500*time.Millisecond); {
			b := readPacket()
			if len(b) < 12 || binary.BigEndian.Uint32(b[8:]) != uint32(k+1) {
				continue
			}
			if b[1]&127 != 96 {
				t.Fatal("invalid payload type")
			}
			receivedPackets++
			receivedBytes += uint64(len(b))
			ps.Write(b[12:])
			if b[1]&128 != 0 {
				frames++
			}
		}
		if source != nil && !bytes.Contains(ps.Bytes(), []byte{0, 0, 1, 0xbc}) {
			t.Fatal("missing program stream map")
		}
		request("BYE", "")
		read(platform)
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
		for _, want := range []string{"SIP ← INVITE", "SIP ← ACK", "SIP ← BYE", "RTP 已连接", "RTP 首包", "RTP 结束", "packets=", "bytes="} {
			if !strings.Contains(log, want) {
				t.Fatalf("missing RTP/SIP diagnostic %q: %s", want, log)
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
