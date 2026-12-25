package gbsim

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Test fixtures are injected only by the test build.
var mainVideo, subVideo []byte

// source 是国标模拟器的媒体源，MP4 与直播流都实现该接口。
type source interface {
	Label() string
	play(ctx context.Context, send func([]byte, uint64) error) error
}

type stream struct {
	started      bool
	channel      string
	source       source
	ctx          context.Context
	cancel       context.CancelFunc
	dest, answer string
	tcp, sub     bool
	playback     bool
	ssrc         uint32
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
	src := d.source
	if channelSource, ok := d.sources[channel]; ok {
		src = channelSource
	}
	s := &stream{channel: channel, source: src}
	var port int
	var proto, addr, session, timing string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "s="):
			session = strings.TrimPrefix(line, "s=")
		case strings.HasPrefix(line, "t="):
			timing = strings.TrimPrefix(line, "t=")
		case strings.HasPrefix(line, "m=video "):
			fmt.Sscanf(line, "m=video %d %s", &port, &proto)
		case strings.HasPrefix(line, "c=IN IP4 "):
			addr = strings.TrimPrefix(line, "c=IN IP4 ")
		case strings.HasPrefix(line, "y="):
			v, _ := strconv.ParseUint(line[2:], 10, 32)
			s.ssrc = uint32(v)
		case line == "a=streamnumber:1" || line == "a=stream:1":
			s.sub = true
		}
	}
	s.tcp = proto == "TCP/RTP/AVP"
	s.playback = session == "Playback"
	// Historic timing is only validated and echoed, never used as an offset.
	// Owl GB28181 SDP uses Unix seconds, not SDP NTP seconds.
	if s.playback {
		fields := strings.Fields(timing)
		if len(fields) != 2 || s.source == nil || s.ssrc == 0 {
			d.reply(h, "488 Not Acceptable Here", "", "")
			return
		}
		start, err1 := strconv.ParseInt(fields[0], 10, 64)
		end, err2 := strconv.ParseInt(fields[1], 10, 64)
		if err1 != nil || err2 != nil || start < 0 || end <= start {
			d.reply(h, "488 Not Acceptable Here", "", "")
			return
		}
		timing = fmt.Sprintf("%d %d", start, end)
	} else {
		timing = "0 0"
	}
	// Do not allow an INVITE to redirect synthetic media to another host. The
	// platform's media address may differ from its SIP peer address when the
	// simulator connects over loopback; accept any address owned by this host.
	peer := d.conn.RemoteAddr().(*net.UDPAddr).IP
	if !allowedMediaIP(addr, peer) || port < 1 || port > 65535 || (!s.tcp && proto != "RTP/AVP") || strings.Contains(body, "a=setup:active") || (session != "Play" && !s.playback) || !strings.Contains(body, "96 PS/90000") {
		d.reply(h, "488 Not Acceptable Here", "", "")
		d.log("拒绝不支持的 SDP 或非平台媒体地址")
		return
	}
	s.dest = net.JoinHostPort(addr, strconv.Itoa(port))
	ip := d.conn.LocalAddr().(*net.UDPAddr).IP.String()
	s.answer = fmt.Sprintf("v=0\r\no=%s 0 0 IN IP4 %s\r\ns=%s\r\nc=IN IP4 %s\r\nt=%s\r\nm=video 9 %s 96\r\na=sendonly\r\na=rtpmap:96 PS/90000\r\n", channel, ip, session, ip, timing, proto)
	if s.tcp {
		s.answer += "a=setup:active\r\na=connection:new\r\n"
	}
	s.answer += fmt.Sprintf("y=%010d\r\n", s.ssrc)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	d.streams[id] = s
	d.reply(h, "200 OK", "Content-Type: application/sdp\r\n", s.answer)
	srcLabel := "默认测试图"
	if src != nil {
		srcLabel = src.Label()
	}
	d.log("INVITE · %s · %s · %s · %s · SSRC=%d · %s · dialog=%s", session, channel, map[bool]string{true: "子码流", false: "主码流"}[s.sub], srcLabel, s.ssrc, proto, traceDialog(id))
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

// allowedMediaIP 允许对端地址，或本机任一网卡地址，避免内嵌模拟器连回环
// 信令时拒绝平台广播的局域网收流地址；其他地址仍拒绝以防媒体被重定向到第三方。
func allowedMediaIP(addr string, peer net.IP) bool {
	ip := net.ParseIP(addr)
	if ip == nil {
		return false
	}
	if ip.Equal(peer) {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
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
	conn, err := dial.DialContext(s.ctx, network, s.dest)
	if err != nil {
		reason = "媒体连接失败"
		return
	}
	defer conn.Close()
	report("已连接")
	stop := context.AfterFunc(s.ctx, func() { conn.Close() })
	defer stop()
	var seq uint16
	packet := make([]byte, 2+12+1200)
	pacer := newRTPPacer(rtpPaceRate, rtpPaceBurst)
	send := func(ps []byte, pts uint64) error {
		for len(ps) > 0 {
			count := min(1200, len(ps))
			b := packet[2 : 14+count]
			b[0] = 0x80
			b[1] = 96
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
				binary.BigEndian.PutUint16(packet[:2], uint16(len(b)))
				b = packet[:len(b)+2]
			} else if err := pacer.wait(s.ctx, len(b)); err != nil {
				return err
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
		if err := s.source.play(s.ctx, send); err != nil && s.ctx.Err() == nil {
			if reason != "媒体发送失败" {
				reason = "媒体推流失败"
			}
			d.mu.Lock()
			d.log("媒体推流失败 · %v", err)
			d.mu.Unlock()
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

func programMap(codec, id byte) []byte {
	return programMapStreams([]psStream{{streamType: codec, streamID: id}})
}
