package gbsim

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

type markerSource struct{ marker string }

func (s markerSource) Label() string { return s.marker }

func (s markerSource) play(ctx context.Context, send func([]byte, uint64) error) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for i := 0; ; i++ {
		if err := send([]byte(s.marker), uint64(i)); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// TestDeviceChannelSourceRouting 验证同一设备的多个通道录制流不会串源。
func TestDeviceChannelSourceRouting(t *testing.T) {
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	platform, mediaA, mediaB := listen(), listen(), listen()
	chA := Channel{ID: "34010000001110000001", Name: "A", Online: true}
	chB := Channel{ID: "34010000001110000002", Name: "B", Online: true}
	d, err := startSources(
		Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"},
		[]Channel{chA, chB},
		map[string]source{
			chA.ID: markerSource{marker: "AAAA"},
			chB.ID: markerSource{marker: "BBBB"},
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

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

	invite := func(call, channel string, media *net.UDPConn, ssrc uint32) {
		body := fmt.Sprintf("v=0\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=streamnumber:0\r\ny=%010d\r\n", media.LocalAddr().(*net.UDPAddr).Port, ssrc)
		request := func(method, body string) string {
			return fmt.Sprintf("%s sip:%s@127.0.0.1 SIP/2.0\r\nVia: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bK%s\r\nCall-ID: %s\r\nCSeq: 1 %s\r\nSubject: %s:0100000001,34010000002000000001:0\r\nContent-Length: %d\r\n\r\n%s", method, channel, call, call, method, channel, len(body), body)
		}
		send(request("INVITE", body))
		resp, _ := read(platform)
		if !bytes.HasPrefix(resp, []byte("SIP/2.0 200")) {
			t.Fatalf("channel %s invite failed: %s", channel, resp)
		}
		send(request("ACK", ""))
	}

	for round := 1; round <= 20; round++ {
		callA := fmt.Sprintf("route-a-%d", round)
		invite(callA, chA.ID, mediaA, uint32(100+round))
		packetA, _ := read(mediaA)
		if len(packetA) < 16 || binary.BigEndian.Uint32(packetA[8:]) != uint32(100+round) || !bytes.Contains(packetA[12:], []byte("AAAA")) {
			t.Fatalf("channel A got wrong stream: %x", packetA)
		}

		callB := fmt.Sprintf("route-b-%d", round)
		invite(callB, chB.ID, mediaB, uint32(200+round))
		packetB, _ := read(mediaB)
		if len(packetB) < 16 || binary.BigEndian.Uint32(packetB[8:]) != uint32(200+round) || !bytes.Contains(packetB[12:], []byte("BBBB")) {
			t.Fatalf("channel B got wrong stream: %x", packetB)
		}

		send(fmt.Sprintf("BYE sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 2 BYE\r\nContent-Length: 0\r\n\r\n", chA.ID, callA))
		read(platform)
		send(fmt.Sprintf("BYE sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 2 BYE\r\nContent-Length: 0\r\n\r\n", chB.ID, callB))
		read(platform)
	}
}
