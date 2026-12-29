package gbsim

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// Exercise real SIP admission without starting FFmpeg: all accepted dialogs
// stay pending ACK, so no media is sent to the synthetic ports.
func TestPlaybackAdmission(t *testing.T) {
	platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer platform.Close()
	const ch = "34010000001320000001"
	d, err := start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"}, []Channel{{ch, "Cam", true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	read := func() (string, *net.UDPAddr) {
		t.Helper()
		_ = platform.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 8192)
		n, a, err := platform.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n]), a
	}
	reg, addr := read()
	_, head, _ := strings.Cut(reg, "\r\n")
	send := func(msg string) {
		t.Helper()
		if _, err := platform.WriteToUDP([]byte(msg), addr); err != nil {
			t.Fatal(err)
		}
	}
	send("SIP/2.0 200 OK\r\n" + head)
	request := func(method, id, body string, status int) {
		t.Helper()
		send(fmt.Sprintf("%s sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 1 %s\r\nContent-Length: %d\r\n\r\n%s", method, ch, id, method, len(body), body))
		reply, _ := read()
		if !strings.HasPrefix(reply, fmt.Sprintf("SIP/2.0 %d", status)) {
			t.Fatalf("unexpected %s response: %s", method, reply)
		}
	}
	base := "v=0\r\ns=Playback\r\nc=IN IP4 127.0.0.1\r\nt=1765000000 1765003600\r\nm=video 9999 RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\ny=1000000001\r\n"
	request("INVITE", "noSource", base, 488)
	d.SetSource(&MP4{})
	for _, tc := range []struct{ old, new string }{
		{"1765000000 1765003600", "1765003600 1765000000"},
		{"1765000000 1765003600", "invalid"},
		{"1000000001", "invalid"},
		{"127.0.0.1", "224.0.0.1"},
		{"s=Playback", "s=Download"},
	} {
		request("INVITE", tc.old, strings.Replace(base, tc.old, tc.new, 1), 488)
	}
	if n := d.State().Streams; n != 0 {
		t.Fatalf("invalid invites created %d streams", n)
	}
	// Live and playback share the same limit. Duplicate invite is idempotent.
	request("INVITE", "live", strings.Replace(strings.Replace(base, "s=Playback", "s=Play", 1), "127.0.0.1", "127.0.0.2", 1), 200)
	for i := range 7 {
		request("INVITE", fmt.Sprintf("replay%d", i), base, 200)
	}
	request("INVITE", "replay0", base, 200)
	request("INVITE", "limit", base, 480)
	if n := d.State().Streams; n != 8 {
		t.Fatalf("expected 8 shared live/playback pending dialogs, got %d", n)
	}
	request("BYE", "replay0", "", 200)
	request("INVITE", "replacement", base, 200)
	if err := d.Change("OFF", ch, ""); err != nil {
		t.Fatal(err)
	}
	if n := d.State().Streams; n != 0 {
		t.Fatalf("offline channel left %d dialogs", n)
	}
	request("INVITE", "offline", base, 480)
}
