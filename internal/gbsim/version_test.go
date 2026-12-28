package gbsim

import (
	"encoding/binary"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The version selection changes only the advertised version; both devices
// execute the same SIP commands and return the same manufacturer/model metadata.
func TestAdvertisedVersionOverUDP(t *testing.T) {
	for _, tc := range []struct{ version, wire string }{
		{"2022", "3.0"}, {"2016", "2.0"}, {"2011", "1.0"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = platform.Close() })
			const id = "34010000001110000001"
			cfg := Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: id, Version: tc.version}
			dev, err := Start(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(dev.Close)
			read := func() (string, *net.UDPAddr) {
				t.Helper()
				if err := platform.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, 8192)
				n, addr, err := platform.ReadFromUDP(buf)
				if err != nil {
					t.Fatal(err)
				}
				got := string(buf[:n])
				if strings.Count(got, "\r\nX-GB-Ver: "+tc.wire+"\r\n") != 1 {
					t.Errorf("unexpected GB version in SIP packet: %s", got)
				}
				return got, addr
			}
			reg, addr := read()
			if !strings.HasPrefix(reg, "REGISTER ") {
				t.Fatalf("unexpected first request: %s", reg)
			}
			_, headers, _ := strings.Cut(reg, "\r\n")
			if _, err = platform.WriteToUDP([]byte("SIP/2.0 200 OK\r\n"+headers), addr); err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{"DeviceInfo", "Catalog"} {
				body := fmt.Sprintf("<Query><CmdType>%s</CmdType><SN>1</SN><DeviceID>%s</DeviceID></Query>", command, id)
				query := fmt.Sprintf("MESSAGE sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 1 MESSAGE\r\nContent-Length: %d\r\n\r\n%s", id, command, len(body), body)
				if _, err = platform.WriteToUDP([]byte(query), addr); err != nil {
					t.Fatal(err)
				}
				ack, _ := read()
				if !strings.HasPrefix(ack, "SIP/2.0 200 OK") {
					t.Fatalf("unexpected response: %s", ack)
				}
				msg, _ := read()
				for _, want := range []string{"<CmdType>" + command + "</CmdType>", "<Manufacturer>GoWVP</Manufacturer>", "<Model>owl</Model>"} {
					if !strings.Contains(msg, want) {
						t.Errorf("%s missing %s: %s", command, want, msg)
					}
				}
			}
		})
	}
}

// Hot switching must preserve the active RTP dialog, SSRC, socket and sequence.
func TestHotVersionSwitchPreservesRTP(t *testing.T) {
	listen := func() *net.UDPConn {
		t.Helper()
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	platform, media := listen(), listen()
	cfg := Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001", Version: "2016"}
	s, err := OpenSession(filepath.Join(t.TempDir(), "simulator.toml"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	dev, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.device = dev
	read := func(c *net.UDPConn) ([]byte, *net.UDPAddr) {
		t.Helper()
		if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 8192)
		n, addr, err := c.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n], addr
	}
	reg, addr := read(platform)
	send := func(msg string) {
		t.Helper()
		if _, err := platform.WriteToUDP([]byte(msg), addr); err != nil {
			t.Fatal(err)
		}
	}
	respond := func(reg []byte) {
		_, headers, _ := strings.Cut(string(reg), "\r\n")
		send("SIP/2.0 200 OK\r\n" + headers)
	}
	respond(reg)
	sdp := fmt.Sprintf("v=0\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\ny=0000000123\r\n", media.LocalAddr().(*net.UDPAddr).Port)
	request := func(method, body string) {
		send(fmt.Sprintf("%s sip:34010000001320000001@127.0.0.1 SIP/2.0\r\nCall-ID: hot-live\r\nCSeq: 1 %s\r\nContent-Length: %d\r\n\r\n%s", method, method, len(body), body))
	}
	request("INVITE", sdp)
	ack, _ := read(platform)
	if !strings.Contains(string(ack), "X-GB-Ver: 2.0\r\n") {
		t.Fatalf("old version missing: %s", ack)
	}
	request("ACK", "")
	before, mediaAddr := read(media)
	dev.mu.Lock()
	live := dev.streams["hot-live"]
	dev.mu.Unlock()
	if live == nil {
		t.Fatal("stream not active")
	}
	if err := s.SetVersion("2022"); err != nil {
		t.Fatal(err)
	}
	renew, renewAddr := read(platform)
	if !strings.HasPrefix(string(renew), "REGISTER ") || !strings.Contains(string(renew), "X-GB-Ver: 3.0\r\n") || !strings.Contains(string(renew), "Expires: 3600\r\n") || renewAddr.String() != addr.String() {
		t.Fatalf("expected renewal on same connection: %s", renew)
	}
	respond(renew)
	after, afterAddr := read(media)
	if afterAddr.String() != mediaAddr.String() || binary.BigEndian.Uint32(after[8:]) != 123 || binary.BigEndian.Uint16(after[2:]) != binary.BigEndian.Uint16(before[2:])+1 {
		t.Fatalf("RTP socket, SSRC or sequence changed after switch")
	}
	dev.mu.Lock()
	sameStream := dev.streams["hot-live"] == live && dev.cfg.Version == "2022"
	dev.mu.Unlock()
	if !sameStream || !s.Status().Running || !s.Status().Registered || s.Status().Config.Version != "2022" {
		t.Fatalf("active session changed: %+v", s.Status())
	}
	reopened, err := OpenSession(s.path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	if reopened.Status().Config.Version != "2022" {
		t.Fatal("switch was not persisted")
	}
	request("BYE", "")
	bye, _ := read(platform)
	if !strings.Contains(string(bye), "X-GB-Ver: 3.0\r\n") {
		t.Fatalf("new version missing from later response: %s", bye)
	}
}
