package gbs

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/gowvp/owl/pkg/zlm"
	"github.com/ixugo/goddd/pkg/conc"
)

type controlDriver struct {
	sms.Driver
	checks []bool
	closed []string
}

func (d *controlDriver) SetRTPTimeoutPaused(_ context.Context, _ *sms.MediaServer, _ string, paused bool, _ uint32) error {
	d.checks = append(d.checks, paused)
	return nil
}

func TestPlaybackINFORealSIP(t *testing.T) {
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	reserved, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reserved.Addr().String()
	port := reserved.Addr().(*net.TCPAddr).Port
	reserved.Close()
	cfg := &conf.Bootstrap{Sip: conf.SIP{Host: "127.0.0.1", Port: port, ID: "34010000002000000001"}}
	transport := sip.NewServer(sipFrom(cfg.Sip))
	go transport.ListenUDPServer(addr)
	go transport.ListenTCPServer(addr)
	transport.WaitReady()
	defer transport.Close()
	devID, chID := "34010000001110000001", "34010000001320000001"
	dev := &Device{IsOnline: true, conn: transport.UDPConn(), source: peer.LocalAddr()}
	channel := &Channel{ChannelID: chID, device: dev}
	node := sms.NewNodeManager(nil)
	driver := new(controlDriver)
	node.RegisterDriver("test", driver)
	api := &GB28181API{cfg: cfg, sms: node, streams: &conc.Map[string, *Streams]{}}
	srv := &Server{Server: transport, gb: api, memoryStorer: playbackMemory{activeTCPMemory{ch: channel}}}
	api.svr = srv
	ch := &ipc.Channel{ID: "gb_fixture", DeviceID: devID, ChannelID: chID}
	parseOne := func(t *testing.T, line string) sip.Header {
		t.Helper()
		hs, e := sip.ParseHeader(line)
		if e != nil || len(hs) != 1 {
			t.Fatal(e)
		}
		return hs[0]
	}
	uri, _ := sip.ParseURI("sip:" + chID + "@" + peer.LocalAddr().String())
	invite := sip.NewRequest("", sip.MethodInvite, uri, sip.DefaultSipVersion, []sip.Header{
		parseOne(t, "Via: SIP/2.0/UDP "+addr+";branch=z9hG4bKoriginal"),
		parseOne(t, "From: <sip:34010000002000000001@3401000000>;tag=original-local"),
		parseOne(t, "To: <sip:"+chID+"@"+peer.LocalAddr().String()+">;tag=original-remote"),
		parseOne(t, "Call-ID: original-dialog"),
		parseOne(t, "CSeq: 47 INVITE"),
		parseOne(t, "Contact: <sip:"+chID+"@"+peer.LocalAddr().String()+">"),
	}, nil)
	resp := sip.NewResponseFromRequest("", invite, 200, "OK", nil)
	p := &Streams{T: 1, Resp: resp, S: time.Unix(100, 0), E: time.Unix(200, 0), CseqNo: 47, playbackSpeed: 1, playbackMedia: &sms.MediaServer{Type: "test"}, DeviceID: devID, ChannelID: chID}
	p.dialogID.Store(new("original-dialog"))
	streamID := PlayStreamID(ch.ID, 1)
	api.streams.Store("play:"+devID+":"+streamID, p)
	seq := 47
	invoke := func(action, body string, status int, extra PlaybackControlInput) (PlaybackControlState, error) {
		t.Helper()
		extra.Action = action
		extra.Session = "original-dialog"
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		type result struct {
			state PlaybackControlState
			err   error
		}
		done := make(chan result, 1)
		go func() { out, e := srv.ControlPlayback(ctx, ch, extra); done <- result{out, e} }()
		peer.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 8192)
		n, source, e := peer.ReadFromUDP(b)
		if e != nil {
			t.Fatal(e)
		}
		raw := string(b[:n])
		seq++
		for _, w := range []string{"INFO sip:", "Call-ID: original-dialog", "tag=original-local", "tag=original-remote", fmt.Sprintf("CSeq: %d INFO", seq), "Application/MANSRTSP", body} {
			if !strings.Contains(raw, w) {
				t.Fatalf("missing %q in %s", w, raw)
			}
		}
		if status != 0 {
			out := fmt.Sprintf("SIP/2.0 %d Fixture\r\n", status)
			head, _, _ := strings.Cut(raw, "\r\n\r\n")
			for _, l := range strings.Split(head, "\r\n") {
				for _, name := range []string{"Via:", "From:", "To:", "Call-ID:", "CSeq:"} {
					if strings.HasPrefix(l, name) {
						out += l + "\r\n"
					}
				}
			}
			out += "Content-Length: 0\r\n\r\n"
			if _, e = peer.WriteToUDP([]byte(out), source); e != nil {
				t.Fatal(e)
			}
		}
		got := <-done
		return got.state, got.err
	}
	out, e := invoke("pause", "PAUSE RTSP/1.0\r\nCSeq: 1\r\nPauseTime: now", 403, PlaybackControlInput{})
	if e == nil || out.Session != "" || !slices.Equal(driver.checks, []bool{true, false}) || p.paused {
		t.Fatalf("403/rollback: %+v %v checks=%v", out, e, driver.checks)
	}
	out, e = invoke("pause", "CSeq: 2\r\nPauseTime: now", 200, PlaybackControlInput{})
	if e != nil || !out.Paused || out.Stream != streamID {
		t.Fatalf("pause %+v %v", out, e)
	}
	_, e = invoke("resume", "Range: npt=now-", 501, PlaybackControlInput{})
	if e == nil || !p.paused || !slices.Equal(driver.checks, []bool{true, false, true, false, true}) {
		t.Fatalf("501/resume rollback %v %v", e, driver.checks)
	}
	_, e = invoke("resume", "Range: npt=now-", 0, PlaybackControlInput{})
	if e == nil || !p.paused {
		t.Fatal("timeout did not fail/rollback")
	}
	out, e = invoke("resume", "Range: npt=now-", 200, PlaybackControlInput{})
	if e != nil || out.Paused {
		t.Fatalf("resume %+v %v", out, e)
	}
	out, e = invoke("seek", "Range: npt=20-", 200, PlaybackControlInput{Position: new(int64(20))})
	if e != nil || out.Position == nil || *out.Position != 20 {
		t.Fatalf("seek %+v %v", out, e)
	}
	out, e = invoke("speed", "Scale: 2", 200, PlaybackControlInput{Speed: new(float64(2))})
	if e != nil || out.Speed != 2 {
		t.Fatalf("speed %+v %v", out, e)
	}
	if original, _ := resp.CSeq(); original.SeqNo != 47 || original.MethodName != sip.MethodInvite {
		t.Fatal("original response mutated")
	}
	bye := p.dialogRequest(sip.MethodBYE)
	if c, _ := bye.CSeq(); c.SeqNo != uint32(seq+1) || c.MethodName != sip.MethodBYE {
		t.Fatal("BYE CSeq not monotonic")
	}
	// A disconnected device must free the paused RTP stream, even when the
	// stream uses an IPC UID and the timeout protection is enabled.
	p.paused = true
	if err := api.logout(devID, func(*ipc.Device) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok := api.streams.Load("play:" + devID + ":" + streamID); ok || !p.ended.Load() || !slices.Equal(driver.closed, []string{streamID}) {
		t.Fatal("paused historical stream leaked on logout")
	}
}

type playbackMemory struct{ activeTCPMemory }

func (m playbackMemory) Load(string) (*Device, bool) { return m.ch.device, true }
func (m playbackMemory) Change(_ string, _ func(*ipc.Device) error, change func(*Device)) error {
	change(m.ch.device)
	return nil
}
func (d *controlDriver) CloseRTPServer(_ context.Context, _ *sms.MediaServer, r *zlm.CloseRTPServerRequest) (*zlm.CloseRTPServerResponse, error) {
	d.closed = append(d.closed, r.StreamID)
	return &zlm.CloseRTPServerResponse{Hit: 1}, nil
}
