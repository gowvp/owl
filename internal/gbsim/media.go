package gbsim

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Test fixtures are injected only by the test build.
var mainVideo, subVideo []byte

type stream struct {
	started      bool
	channel      string
	source       *MP4
	ctx          context.Context
	cancel       context.CancelFunc
	dest, answer string
	tcp, sub     bool
	listener     *net.TCPListener
	playback     bool
	control      *playbackControl
	historyStart int64
	inviteHeader textproto.MIMEHeader
	ssrc         uint32
	payloadType  byte
}

func (d *Device) invite(h textproto.MIMEHeader, uri, body string) {
	id := h.Get("Call-ID")
	if old := d.streams[id]; old != nil {
		d.reply(h, "200 OK", "Content-Type: application/sdp\r\n", old.answer)
		return
	}
	channel, _, _ := strings.Cut(h.Get("Subject"), ":")
	if channel == "" {
		channel, _, _ = strings.Cut(strings.TrimPrefix(uri, "sip:"), "@")
	}
	found := false
	for _, c := range d.state.Channels {
		if c.ID == channel && c.Online {
			found = true
		}
	}
	if !found || len(d.streams) >= 8 {
		d.reply(h, "480 Temporarily Unavailable", "", "")
		d.log("INVITE 拒绝 · 通道不可用或达到推流上限")
		return
	}
	s := &stream{channel: channel, source: d.source}
	offer, err := parseMediaOffer(body)
	if err != nil {
		d.reply(h, "488 Not Acceptable Here", "", "")
		d.log("INVITE 拒绝 · %s", err)
		return
	}
	s.tcp = offer.proto == "TCP/RTP/AVP"
	s.sub = offer.sub
	s.ssrc = offer.ssrc
	s.payloadType = offer.pt
	s.playback = strings.EqualFold(offer.session, "Playback") || strings.EqualFold(offer.session, "Download")
	timing, session := "0 0", "Play"
	// The historical range controls both source position and finite completion.
	if s.playback {
		session = "Playback"
		if strings.EqualFold(offer.session, "Download") {
			session = "Download"
		}
		fields := strings.Fields(offer.timing)
		if len(fields) != 2 || s.source == nil || s.ssrc == 0 {
			d.reply(h, "488 Not Acceptable Here", "", "")
			d.log("INVITE 拒绝 · 回放时间、视频源或 SSRC 无效")
			return
		}
		begin, err1 := strconv.ParseInt(fields[0], 10, 64)
		end, err2 := strconv.ParseInt(fields[1], 10, 64)
		if err1 != nil || err2 != nil || begin < 0 || end <= begin || end-begin > int64(maxRecordRange/time.Second) {
			d.reply(h, "488 Not Acceptable Here", "", "")
			d.log("INVITE 拒绝 · 回放时间范围无效")
			return
		}
		timing = fmt.Sprintf("%d %d", begin, end)
		s.control = newPlaybackControl(end-begin, offer.downloadSpeed)
		s.historyStart = begin
		s.inviteHeader = h
	}
	// SIP is a connected UDP socket or TCP connection. receive() only accepts
	// requests after registration; that trusted platform may negotiate a
	// distinct media node. Do not infer media destination from the SIP address.
	s.dest = net.JoinHostPort(offer.addr.String(), strconv.Itoa(offer.port))
	ip := addrIP(d.conn.LocalAddr()).String()
	port := 9
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if offer.passive {
		// Select the route toward the SDP media peer, not the SIP platform.
		probe, e := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IP(offer.addr.AsSlice()), Port: offer.port})
		if e != nil {
			s.cancel()
			d.reply(h, "488 Not Acceptable Here", "", "")
			return
		}
		local := probe.LocalAddr().(*net.UDPAddr).IP
		probe.Close()
		s.listener, e = net.ListenTCP("tcp4", &net.TCPAddr{IP: local})
		if e != nil {
			s.cancel()
			d.reply(h, "500 Server Internal Error", "", "")
			return
		}
		context.AfterFunc(s.ctx, func() { s.listener.Close() })
		ip = local.String()
		port = s.listener.Addr().(*net.TCPAddr).Port
	}
	s.answer = fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=%s\r\nc=IN IP4 %s\r\nt=%s\r\nm=video %d %s %d\r\na=sendonly\r\na=rtpmap:%d PS/90000\r\n", channel, ip, session, ip, timing, port, offer.proto, offer.pt, offer.pt)
	if s.tcp {
		if offer.passive {
			s.answer += "a=setup:passive\r\n"
		} else {
			s.answer += "a=setup:active\r\n"
		}
		s.answer += "a=connection:new\r\n"
	}
	s.answer += fmt.Sprintf("y=%010d\r\n", s.ssrc)
	d.streams[id] = s
	d.reply(h, "200 OK", "Content-Type: application/sdp\r\n", s.answer)
	d.log("INVITE · %s · %s · %s · SSRC=%d · %s · dialog=%s", session, channel, map[bool]string{true: "子码流", false: "主码流"}[s.sub], s.ssrc, offer.proto, traceDialog(id))
	time.AfterFunc(10*time.Second, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.streams[id] == s && !s.started {
			s.cancel()
			delete(d.streams, id)
			d.log("INVITE · ACK 超时 · dialog=%s", traceDialog(id))
		}
	})
}
func (d *Device) release(id string, s *stream) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.streams[id] == s {
		delete(d.streams, id)
	}
}
func (d *Device) push(id string, s *stream) {
	defer d.release(id, s)
	defer s.cancel()
	network := "udp4"
	if s.tcp {
		network = "tcp4"
	}
	var packets, bytesSent uint64
	reason := "媒体已结束"
	dialog := traceDialog(id)
	nextReport := time.Now().Add(15 * time.Second)
	report := func(event string) {
		d.mu.Lock()
		d.log("RTP %s · %s · SSRC=%d · dialog=%s · packets=%d · bytes=%d", event, network, s.ssrc, dialog, packets, bytesSent)
		d.mu.Unlock()
	}
	defer func() {
		if s.ctx.Err() != nil {
			reason = "已停止"
		}
		report("结束 · " + reason)
	}()
	dial := net.Dialer{Timeout: 5 * time.Second}
	var conn net.Conn
	var err error
	if s.listener != nil {
		// The listener lives from SDP answer until ACK/accept/cancel. Reject
		// unexpected peer IPs, but allow any source port of the negotiated peer.
		defer s.listener.Close()
		_ = s.listener.SetDeadline(time.Now().Add(5 * time.Second))
		peer, _, _ := net.SplitHostPort(s.dest)
		for {
			conn, err = s.listener.AcceptTCP()
			if err != nil {
				break
			}
			if addrIP(conn.RemoteAddr()).Equal(net.ParseIP(peer)) {
				break
			}
			conn.Close()
		}
		if err == nil {
			_ = s.listener.Close()
		}
	} else {
		conn, err = dial.DialContext(s.ctx, network, s.dest)
	}
	if err != nil {
		reason = "媒体连接失败"
		return
	}
	defer conn.Close()
	report("已连接")
	stop := context.AfterFunc(s.ctx, func() { conn.Close() })
	defer stop()
	var seq uint16
	send := func(ps []byte, pts uint64) error {
		for len(ps) > 0 {
			count := min(1200, len(ps))
			var packet [1214]byte
			b := packet[2 : 14+count]
			b[0] = 0x80
			b[1] = s.payloadType
			if count == len(ps) {
				b[1] |= 0x80
			}
			binary.BigEndian.PutUint16(b[2:], seq)
			seq++
			binary.BigEndian.PutUint32(b[4:], uint32(pts))
			binary.BigEndian.PutUint32(b[8:], s.ssrc)
			copy(b[12:], ps[:count])
			ps = ps[count:]
			if s.tcp {
				binary.BigEndian.PutUint16(packet[:], uint16(len(b)))
				b = packet[:len(b)+2]
			}
			conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if _, err := conn.Write(b); err != nil {
				reason = "媒体发送失败"
				return err
			}
			packets++
			bytesSent += uint64(12 + count)
			if packets == 1 {
				report("首包")
			} else if time.Now().After(nextReport) {
				report("统计")
				nextReport = time.Now().Add(15 * time.Second)
			}
		}
		return nil
	}
	if s.source != nil {
		var err error
		if s.playback {
			err = s.source.playHistorical(s.ctx, s.historyStart, s.control, send)
		} else {
			err = s.source.play(s.ctx, send)
		}
		if errors.Is(err, errPlaybackEnd) {
			reason = "录像结束"
			d.completePlayback(id, s)
		} else if err != nil && s.ctx.Err() == nil {
			if reason != "媒体发送失败" {
				reason = "MP4 推流失败"
			}
		}
		return
	}
	clip := mainVideo
	if s.sub {
		clip = subVideo
	}
	frames := bytes.Split(clip, []byte{0, 0, 0, 1, 9})[1:]
	if len(frames) == 0 {
		return
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()

	for n := 0; ; n++ {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		pts := uint64(n) * 9000
		ps := pack(frames[n%len(frames)], pts)
		if err := send(ps, pts); err != nil {
			return
		}
	}
}

// MPEG-2 PS pack, program stream map (AVC stream 0xe0) and one PES per access unit.
func pack(frame []byte, t uint64) []byte {
	p := []byte{0, 0, 1, 0xba, 0x44 | byte(t>>27)&0x38 | byte(t>>28)&3, byte(t >> 20), 4 | byte(t>>12)&0xf8 | byte(t>>13)&3, byte(t >> 5), 4 | byte(t<<3), 1, 0, 0x13, 0x8b, 0xf8}
	if t%90000 == 0 {
		p = append(p, programMap(0x1b, 0xe0)...)

	}
	p = append(p, 0, 0, 1, 0xe0)
	p = binary.BigEndian.AppendUint16(p, uint16(len(frame)+13))
	p = append(p, 0x80, 0x80, 5, 0x21|byte(t>>29)&14, byte(t>>22), 1|byte(t>>14), byte(t>>7), 1|byte(t<<1), 0, 0, 0, 1, 9)
	return append(p, frame...)
}

func programMap(codec, id byte, audio ...bool) []byte {
	m := []byte{0, 0, 1, 0xbc, 0, 14, 0xe0, 0xff, 0, 0, 0, 4, codec, id, 0, 0}
	if len(audio) > 0 && audio[0] {
		m[5] = 18
		m[11] = 8
		m = append(m, 0x90, 0xc0, 0, 0)
	}
	crc := uint32(0xffffffff)
	for _, v := range m {
		crc ^= uint32(v) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return binary.BigEndian.AppendUint32(m, crc)
}

// Notify the platform of historical end and terminate the original dialog.
// Device.Close or an incoming BYE may win the race; do not send after either.
func (d *Device) completePlayback(id string, s *stream) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || !d.state.Registered || s.ctx.Err() != nil || d.streams[id] != s {
		return
	}
	d.sendXML("Notify", "MediaStatus", uint64(d.seq+1), s.channel, "<NotifyType>121</NotifyType>")
	h := s.inviteHeader
	target := d.platform()
	if contact := h.Get("Contact"); contact != "" {
		if _, rest, ok := strings.Cut(contact, "<"); ok {
			if uri, _, ok := strings.Cut(rest, ">"); ok && strings.HasPrefix(uri, "sip:") {
				target = uri
			}
		}
	}
	d.seq++
	msg := fmt.Sprintf("BYE %s SIP/2.0\r\nVia: SIP/2.0/%s %s;rport;branch=z9hG4bK%s\r\nFrom: %s\r\nTo: %s\r\nContact: %s\r\nCall-ID: %s\r\nCSeq: %d BYE\r\nMax-Forwards: 70\r\n%sContent-Length: 0\r\n\r\n", target, d.cfg.Transport, d.conn.LocalAddr(), token(), h.Get("To"), h.Get("From"), d.contact(), id, d.seq, d.cfg.versionHeader())
	if err := d.writeSIP(msg); err != nil {
		d.log("录像结束 · BYE 发送失败")
	} else {
		d.traceSIP("→", fmt.Sprintf("%d BYE", d.seq), id, "", "Playback")
	}
	delete(d.streams, id)
}
