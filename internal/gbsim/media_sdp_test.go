package gbsim

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestMediaOfferCompatibility(t *testing.T) {
	base := "v=0\r\ns=Play\r\nc=IN IP4 192.0.2.1\r\nt=0 0\r\n"
	for _, tc := range []struct {
		name, sdp, addr string
		port            int
		pt              byte
		bad             bool
	}{
		{"different receiver", base + "m=video 30000 RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\n", "192.0.2.1", 30000, 96, false},
		{"explicit other PT", base + "m=video 31000 RTP/AVP 96 111\r\na=rtpmap:96 H264/90000\r\na=rtpmap:111 ps/90000\r\n", "192.0.2.1", 31000, 111, false},
		{"no rtpmap", base + "m=video 32000 RTP/AVP 105\r\n", "192.0.2.1", 32000, 105, false},
		{"media c and audio ignored", base + "m=audio 8888 RTP/AVP 8\r\nc=IN IP4 192.0.2.3\r\na=setup:active\r\nm=video 33000 tcp/rtp/avp 106\r\nc=IN IP4 192.0.2.4\r\na=setup:passive\r\nm=audio 9999 RTP/AVP 8\r\nc=IN IP4 192.0.2.5\r\n", "192.0.2.4", 33000, 106, false},
		{"disabled video ignored", base + "m=video 0 RTP/AVP 96\r\nm=video 34000 RTP/AVP 112\r\n", "192.0.2.1", 34000, 112, false},
		{"multicast", strings.Replace(base, "192.0.2.1", "224.0.0.1", 1) + "m=video 30000 RTP/AVP 96\r\n", "", 0, 0, true},
		{"bad port", base + "m=video 65536 RTP/AVP 96\r\n", "", 0, 0, true},
		{"bad proto", base + "m=video 30000 UDP/INVALID 96\r\n", "", 0, 0, true},
		{"bad PT", base + "m=video 30000 RTP/AVP 128\r\n", "", 0, 0, true},
		{"explicit incompatible mapping", base + "m=video 30000 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n", "", 0, 0, true},
		{"active TCP supported", base + "m=video 30000 TCP/RTP/AVP 96\r\na=setup:active\r\n", "192.0.2.1", 30000, 96, false},
		{"no video", base + "m=audio 30000 RTP/AVP 8\r\n", "", 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMediaOffer(tc.sdp)
			if tc.bad {
				if err == nil {
					t.Fatal("invalid SDP accepted")
				}
				return
			}
			if err != nil || got.addr.String() != tc.addr || got.port != tc.port || got.pt != tc.pt {
				t.Fatalf("offer %+v err=%v", got, err)
			}
		})
	}
}

// A real connected UDP SIP device only admits requests from its platform,
// after successful registration, and sends the negotiated PT to the chosen
// receiver. Stranger packets sent to its socket must never open a dialog.
func TestMediaRegistrationAndNegotiatedPayload(t *testing.T) {
	listen := func() *net.UDPConn {
		c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	platform, media, stranger := listen(), listen(), listen()
	d, e := Start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	read := func(c *net.UDPConn) (string, *net.UDPAddr) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 8192)
		n, addr, e := c.ReadFromUDP(b)
		if e != nil {
			t.Fatal(e)
		}
		return string(b[:n]), addr
	}
	reg, addr := read(platform)
	_, headers, _ := strings.Cut(reg, "\r\n")
	body := fmt.Sprintf("v=0\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 98 112\r\na=rtpmap:98 H264/90000\r\na=rtpmap:112 PS/90000\r\ny=123\r\n", media.LocalAddr().(*net.UDPAddr).Port)
	req := func(method, id, body string) string {
		return fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 1 %s\r\nContent-Length: %d\r\n\r\n%s", method, id, method, len(body), body)
	}
	send := func(c *net.UDPConn, msg string) {
		t.Helper()
		if _, e := c.WriteToUDP([]byte(msg), addr); e != nil {
			t.Fatal(e)
		}
	}
	send(platform, req("INVITE", "before-register", body))
	if r, _ := read(platform); !strings.HasPrefix(r, "SIP/2.0 480") {
		t.Fatal(r)
	}
	send(platform, "SIP/2.0 200 OK\r\n"+headers)
	for until := time.Now().Add(time.Second); !d.State().Registered && time.Now().Before(until); {
		time.Sleep(time.Millisecond)
	}
	if !d.State().Registered {
		t.Fatal("registration failed")
	}
	send(stranger, req("INVITE", "stranger", body))
	send(stranger, req("ACK", "stranger", ""))
	time.Sleep(100 * time.Millisecond)
	if d.State().Streams != 0 {
		t.Fatal("stranger created stream")
	}
	send(platform, req("INVITE", "real", body))
	if r, _ := read(platform); !strings.HasPrefix(r, "SIP/2.0 200") || !strings.Contains(r, "a=rtpmap:112 PS/90000") {
		t.Fatal(r)
	}
	send(platform, req("ACK", "real", ""))
	media.SetReadDeadline(time.Now().Add(2 * time.Second))
	b := make([]byte, 2048)
	n, e := media.Read(b)
	if e != nil || n < 12 || b[1]&127 != 112 || binary.BigEndian.Uint32(b[8:12]) != 123 {
		t.Fatalf("bad negotiated RTP n=%d err=%v", n, e)
	}
	send(platform, req("BYE", "real", ""))
	if r, _ := read(platform); !strings.HasPrefix(r, "SIP/2.0 200") {
		t.Fatal(r)
	}
}

func TestDownloadSpeedOffer(t *testing.T) {
	const sdp = "v=0\r\ns=Download\r\nc=IN IP4 127.0.0.1\r\nt=100 200\r\nm=video 30000 RTP/AVP 96\r\n"
	for _, v := range []struct {
		attr string
		want float64
		bad  bool
	}{
		{"", 1, false}, {"a=downloadspeed:4\r\n", 4, false}, {"a=downloadspeed:NaN\r\n", 0, true}, {"a=downloadspeed:0\r\n", 0, true}, {"a=downloadspeed:999\r\n", 0, true},
	} {
		got, err := parseMediaOffer(sdp + v.attr)
		if v.bad {
			if err == nil {
				t.Fatal("invalid speed accepted")
			}
			continue
		}
		if err != nil || got.downloadSpeed != v.want {
			t.Fatalf("got %+v %v", got, err)
		}
	}
}
