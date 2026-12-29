package gbsim

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSIPStreamFraming(t *testing.T) {
	msg := func(body string) string {
		return fmt.Sprintf("MESSAGE sip:abc SIP/2.0\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}
	first, second := msg("中文\r\n\r\n"), msg("")
	var stream sipStream
	for _, b := range []byte(first[:len(first)-1]) {
		stream.pending = append(stream.pending, b)
		if got, err := stream.next(); got != "" || err != nil {
			t.Fatalf("partial emitted: %q %v", got, err)
		}
	}
	stream.pending = append(stream.pending, []byte(first[len(first)-1:]+second)...)
	for _, want := range []string{first, second, ""} {
		if got, err := stream.next(); got != want || err != nil {
			t.Fatalf("got %q %v want %q", got, err, want)
		}
	}
	for _, bad := range []string{
		"MESSAGE x SIP/2.0\r\nContent-Length: -1\r\n\r\n",
		"MESSAGE x SIP/2.0\r\nContent-Length: 1048577\r\n\r\n",
		"MESSAGE x SIP/2.0\r\nContent-Length: 0\r\nl: 0\r\n\r\n",
		"MESSAGE x SIP/2.0\r\n\r\n", strings.Repeat("x", maxSIPHeader+1),
	} {
		stream.pending = []byte(bad)
		if _, err := stream.next(); err == nil {
			t.Fatal("accepted invalid framing")
		}
	}
}

func TestTransportPersistenceAndRunningGuard(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg := Config{Server: listener.Addr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"}
	path := filepath.Join(t.TempDir(), "simulator.toml")
	session, err := OpenSession(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status().Config.Transport != "UDP" {
		t.Fatal("legacy not UDP")
	}
	if err = session.SetTransport("TCP"); err != nil {
		t.Fatal(err)
	}
	if err = session.SaveConfig(cfg, nil); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSession(path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Status().Config.Transport != "TCP" {
		t.Fatal("not persisted")
	}
	if err = s.SetTransport("TLS"); err == nil {
		t.Fatal("invalid transport accepted")
	}
	s.device, err = Start(s.Status().Config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(buf[:n]), "Via: SIP/2.0/TCP") || !strings.Contains(string(buf[:n]), ";transport=tcp>") {
		t.Fatal("not TCP signaling")
	}
	if err = s.SetTransport("UDP"); err == nil {
		t.Fatal("changed while running")
	}
	s.Stop()
	if err = s.SetTransport("UDP"); err != nil {
		t.Fatal(err)
	}
}

func TestTCPFragmentedAndCoalescedOnWire(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	id := "34010000001110000001"
	d, err := Start(Config{Server: ln.Addr().String(), Platform: "34010000002000000001", Device: id, Transport: "TCP", Password: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var parser sipStream
	read := func() string {
		t.Helper()
		_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
		for {
			msg, err := parser.next()
			if err != nil {
				t.Fatal(err)
			}
			if msg != "" {
				return msg
			}
			b := make([]byte, 1024)
			n, err := c.Read(b)
			if err != nil {
				t.Fatal(err)
			}
			parser.pending = append(parser.pending, b[:n]...)
		}
	}
	response := func(req, status, extra string) string {
		var head strings.Builder
		for _, line := range strings.Split(req, "\r\n") {
			if strings.HasPrefix(line, "Call-ID:") || strings.HasPrefix(line, "CSeq:") {
				head.WriteString(line + "\r\n")
			}
		}
		return "SIP/2.0 " + status + "\r\n" + head.String() + extra + "Content-Length: 0\r\n\r\n"
	}
	write := func(msg string) {
		t.Helper()
		if _, err := c.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	reg := read()
	challenge := response(reg, "401 Unauthorized", "WWW-Authenticate: Digest realm=\"test\", nonce=\"test\", algorithm=MD5\r\n")
	write(challenge[:20])
	time.Sleep(1200 * time.Millisecond) // crossing the actual device read deadline must preserve framing
	write(challenge[20:])
	retry := read()
	if !strings.Contains(retry, "Authorization: Digest") {
		t.Fatal("missing Digest")
	}
	query := func(cmd string) string {
		body := fmt.Sprintf("<Query><CmdType>%s</CmdType><SN>8</SN><DeviceID>%s</DeviceID></Query>", cmd, id)
		return fmt.Sprintf("MESSAGE sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 7 MESSAGE\r\nContent-Length: %d\r\n\r\n%s", id, cmd, len(body), body)
	}
	write(response(retry, "200 OK", "") + query("DeviceInfo") + query("Catalog"))
	var got strings.Builder
	for range 4 {
		got.WriteString(read())
	}
	for _, want := range []string{"<CmdType>DeviceInfo</CmdType>", "<CmdType>Catalog</CmdType>", "<Manufacturer>GoWVP</Manufacturer>", "SIP/2.0 200 OK"} {
		if !strings.Contains(got.String(), want) {
			t.Fatalf("missing %s: %s", want, got.String())
		}
	}
	d.mu.Lock()
	d.nextBeat = time.Now()
	d.mu.Unlock()
	if beat := read(); !strings.Contains(beat, "<CmdType>Keepalive</CmdType>") {
		t.Fatal("missing TCP heartbeat", beat)
	}
	// A TCP SIP session can independently negotiate UDP RTP.
	media, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	body := fmt.Sprintf("v=0\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=video %d RTP/AVP 110\r\ny=0000000001\r\n", media.LocalAddr().(*net.UDPAddr).Port)
	mediaReq := func(method, body string) string {
		return fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nCall-ID: media\r\nCSeq: 9 %s\r\nContent-Length: %d\r\n\r\n%s", method, method, len(body), body)
	}
	write(mediaReq("INVITE", body))
	if answer := read(); !strings.HasPrefix(answer, "SIP/2.0 200") || !strings.Contains(answer, "RTP/AVP 110") {
		t.Fatal("TCP SIP / UDP RTP SDP failed", answer)
	}
	write(mediaReq("ACK", ""))
	_ = media.SetReadDeadline(time.Now().Add(3 * time.Second))
	packet := make([]byte, 2048)
	if n, err := media.Read(packet); err != nil || n < 12 || packet[0]>>6 != 2 || packet[1]&127 != 110 {
		t.Fatalf("no RTP over UDP: n=%d err=%v", n, err)
	}
	write(mediaReq("BYE", ""))
	if reply := read(); !strings.HasPrefix(reply, "SIP/2.0 200") {
		t.Fatal("BYE failed", reply)
	}
	d.Close()
	if bye := read(); !strings.HasPrefix(bye, "REGISTER ") || !strings.Contains(bye, "Expires: 0") {
		t.Fatal("missing TCP unregister", bye)
	}
}
