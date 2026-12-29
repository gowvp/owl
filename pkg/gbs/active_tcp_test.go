package gbs

import (
	"context"
	"errors"
	"fmt"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/gowvp/owl/pkg/zlm"
	"github.com/ixugo/goddd/pkg/conc"
	"net"
	"strings"
	"testing"
	"time"
)

func TestActiveRTPAnswer(t *testing.T) {
	peer := &net.UDPAddr{IP: net.ParseIP("192.168.1.10"), Port: 5060}
	base := "v=0\r\ns=Play\r\nc=IN IP4 192.168.1.20\r\nt=0 0\r\nm=audio 5060 RTP/AVP 8\r\nc=IN IP4 192.168.1.99\r\nm=video 40000 TCP/RTP/AVP 96\r\na=setup:passive\r\na=rtpmap:96 PS/90000\r\n"
	for _, tc := range []struct {
		name, body, ip string
		port           int
		bad            bool
	}{
		{"separate media endpoint", base, "192.168.1.20", 40000, false},
		{"media level address", base + "c=IN IP4 192.168.2.21\r\n", "192.168.2.21", 40000, false},
		{"missing passive", "v=0\r\nc=IN IP4 192.168.1.20\r\nm=video 40000 TCP/RTP/AVP 96\r\na=setup:active\r\n", "", 0, true},
		{"invalid port", "v=0\r\nc=IN IP4 192.168.1.20\r\nm=video 65536 TCP/RTP/AVP 96\r\na=setup:passive\r\n", "", 0, true},
		{"metadata", "v=0\r\nc=IN IP4 169.254.169.254\r\nm=video 80 TCP/RTP/AVP 96\r\na=setup:passive\r\n", "", 0, true},
		{"loopback from LAN", "v=0\r\nc=IN IP4 127.0.0.1\r\nm=video 80 TCP/RTP/AVP 96\r\na=setup:passive\r\n", "", 0, true},
		{"hostname rejected", "v=0\r\nc=IN IP4 localhost\r\nm=video 40000 TCP/RTP/AVP 96\r\na=setup:passive\r\n", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip, port, e := activeRTPAnswer(tc.body, peer)
			if tc.bad {
				if e == nil {
					t.Fatal("accepted invalid SDP")
				}
				return
			}
			if e != nil || ip != tc.ip || port != tc.port {
				t.Fatalf("got %s:%d %v", ip, port, e)
			}
		})
	}
	public := &net.UDPAddr{IP: net.ParseIP("203.0.113.1"), Port: 5060}
	if _, _, e := activeRTPAnswer(base, public); e == nil {
		t.Fatal("public peer redirected to private network")
	}
}

type activeTCPMemory struct {
	fakeMemoryStorer
	ch *Channel
}

func (m activeTCPMemory) GetChannel(deviceID, channelID string) (*Channel, bool) { return m.ch, true }

type activeTCPDriver struct {
	sms.Driver
	opened, connected, closed []string
}

func (d *activeTCPDriver) OpenRTPServer(_ context.Context, _ *sms.MediaServer, r *zlm.OpenRTPServerRequest) (*zlm.OpenRTPServerResponse, error) {
	d.opened = append(d.opened, r.StreamID)
	return &zlm.OpenRTPServerResponse{Port: 45000}, nil
}
func (d *activeTCPDriver) ConnectRTPServer(_ context.Context, _ *sms.MediaServer, id, host string, port int) error {
	d.connected = append(d.connected, id)
	return errors.New("fixture failed dial")
}
func (d *activeTCPDriver) CloseRTPServer(_ context.Context, _ *sms.MediaServer, r *zlm.CloseRTPServerRequest) (*zlm.CloseRTPServerResponse, error) {
	d.closed = append(d.closed, r.StreamID)
	return &zlm.CloseRTPServerResponse{Hit: 1}, nil
}

// Real SIP 200 -> ACK -> BYE for invalid endpoint or media connector failure.
// Media adapter is isolated to deterministically check exact stream allocation.
func TestActiveRTPFailedInviteCleanup(t *testing.T) {
	for _, invalid := range []bool{true, false} {
		t.Run(fmt.Sprintf("invalid=%t", invalid), func(t *testing.T) {
			peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			reservation, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := reservation.Addr().String()
			port := reservation.Addr().(*net.TCPAddr).Port
			reservation.Close()
			cfg := &conf.Bootstrap{Sip: conf.SIP{Host: "127.0.0.1", Port: port, ID: "34010000002000000001"}}
			transport := sip.NewServer(sipFrom(cfg.Sip))
			go transport.ListenUDPServer(addr)
			go transport.ListenTCPServer(addr)
			transport.WaitReady()
			defer transport.Close()
			devID, chID := "34010000001110000001", "34010000001320000001"
			dev := &Device{IsOnline: true, conn: transport.UDPConn(), source: peer.LocalAddr()}
			ch := &Channel{ChannelID: chID, device: dev}
			node := sms.NewNodeManager(nil)
			driver := new(activeTCPDriver)
			node.RegisterDriver("test", driver)
			api := &GB28181API{cfg: cfg, sms: node, streams: &conc.Map[string, *Streams]{}}
			api.svr = &Server{Server: transport, gb: api, memoryStorer: activeTCPMemory{ch: ch}}
			input := &PlayInput{Channel: &ipc.Channel{ID: "gb_fixture", DeviceID: devID, ChannelID: chID}, SMS: &sms.MediaServer{Type: "test", SDPIP: "127.0.0.1"}, StreamMode: 2, T: 1, StartTime: 100, EndTime: 200}
			done := make(chan error, 1)
			go func() { done <- api.Play(input) }()
			read := func() (string, *net.UDPAddr) {
				t.Helper()
				peer.SetReadDeadline(time.Now().Add(5 * time.Second))
				b := make([]byte, 8192)
				n, a, e := peer.ReadFromUDP(b)
				if e != nil {
					t.Fatal(e)
				}
				return string(b[:n]), a
			}
			invite, source := read()
			if !strings.HasPrefix(invite, "INVITE ") {
				t.Fatal(invite)
			}
			head := "SIP/2.0 200 OK\r\n"
			for _, line := range strings.Split(invite, "\r\n") {
				if strings.HasPrefix(line, "Via:") || strings.HasPrefix(line, "From:") || strings.HasPrefix(line, "Call-ID:") || strings.HasPrefix(line, "CSeq:") {
					head += line + "\r\n"
				} else if strings.HasPrefix(line, "To:") {
					head += line + ";tag=fixture\r\n"
				}
			}
			setup := "passive"
			if invalid {
				setup = "active"
			}
			body := fmt.Sprintf("v=0\r\ns=Playback\r\nc=IN IP4 127.0.0.1\r\nt=100 200\r\nm=video 46000 TCP/RTP/AVP 96\r\na=setup:%s\r\n", setup)
			response := head + fmt.Sprintf("Contact: <sip:%s@%s>\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", devID, peer.LocalAddr(), len(body), body)
			if _, err = peer.WriteToUDP([]byte(response), source); err != nil {
				t.Fatal(err)
			}
			ack, _ := read()
			if !strings.HasPrefix(ack, "ACK ") {
				t.Fatalf("expected ACK, got %s", ack)
			}
			bye, _ := read()
			if !strings.HasPrefix(bye, "BYE ") {
				t.Fatalf("expected BYE, got %s", bye)
			}
			select {
			case e := <-done:
				if e == nil {
					t.Fatal("failed connection reported success")
				}
			case <-time.After(time.Second):
				t.Fatal("play did not terminate")
			}
			wantConnect := 1
			if invalid {
				wantConnect = 0
			}
			if len(driver.opened) != 1 || len(driver.closed) != 1 || driver.opened[0] != driver.closed[0] || len(driver.connected) != wantConnect {
				t.Fatalf("open=%v connect=%v close=%v", driver.opened, driver.connected, driver.closed)
			}
			if _, ok := api.streams.Load("play:" + devID + ":gb_fixture_playback"); ok {
				t.Fatal("stale dialog after failure")
			}
		})
	}
}
