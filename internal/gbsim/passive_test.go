package gbsim

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTCPPassiveRTP(t *testing.T) {
	platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer platform.Close()
	d, err := Start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	read := func() (string, *net.UDPAddr) {
		t.Helper()
		platform.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 8192)
		n, a, e := platform.ReadFromUDP(buf)
		if e != nil {
			t.Fatal(e)
		}
		return string(buf[:n]), a
	}
	reg, addr := read()
	_, head, _ := strings.Cut(reg, "\r\n")
	send := func(msg string) {
		t.Helper()
		if _, e := platform.WriteToUDP([]byte(msg), addr); e != nil {
			t.Fatal(e)
		}
	}
	send("SIP/2.0 200 OK\r\n" + head)
	req := func(method, body string) {
		send(fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nCall-ID: passive-dialog\r\nCSeq: 1 %s\r\nContent-Length: %d\r\n\r\n%s", method, method, len(body), body))
	}
	req("INVITE", "v=0\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nm=video 9 TCP/RTP/AVP 111\r\na=setup:active\r\ny=123\r\n")
	resp, _ := read()
	if !strings.HasPrefix(resp, "SIP/2.0 200") || !strings.Contains(resp, "a=setup:passive") {
		t.Fatal(resp)
	}
	var port int
	for line := range strings.SplitSeq(resp, "\r\n") {
		if strings.HasPrefix(line, "m=video ") {
			port, _ = strconv.Atoi(strings.Fields(line)[1])
		}
	}
	if port <= 9 {
		t.Fatalf("no actual listen port: %s", resp)
	}
	media, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	req("ACK", "")
	media.SetReadDeadline(time.Now().Add(3 * time.Second))
	var n uint16
	if err := binary.Read(media, binary.BigEndian, &n); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, n)
	if _, err = io.ReadFull(media, buf); err != nil {
		t.Fatal(err)
	}
	if len(buf) < 16 || buf[1]&127 != 111 || binary.BigEndian.Uint32(buf[8:12]) != 123 || string(buf[12:16]) != "\x00\x00\x01\xba" {
		t.Fatalf("bad packet: %x", buf[:min(len(buf), 16)])
	}
	req("BYE", "")
	resp, _ = read()
	if !strings.HasPrefix(resp, "SIP/2.0 200") {
		t.Fatal(resp)
	}
	if d.State().Streams != 0 {
		t.Fatal("dialog leak")
	}
	if c, e := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second); e == nil {
		c.Close()
		t.Fatal("listener leaked")
	}
}
