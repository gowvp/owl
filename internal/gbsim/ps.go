package gbsim

import (
	"encoding/binary"
	"errors"
)

const tsPacketSize = 188
const tsMask = (uint64(1) << 33) - 1

// codecInfo 描述直播源最终写入 GB28181 PS 的音视频流类型。
type codecInfo struct {
	video     byte // PS 流类型：0x1b H264，0x24 H265
	videoName string
	audio     byte // PS 流类型：0x0f AAC，0x90 G711A，0x91 G711U；0 表示无音频
	audioName string
}

type psStream struct {
	streamType byte
	streamID   byte
}

func crc32MPEG(data []byte) uint32 {
	crc := uint32(0xffffffff)
	for _, v := range data {
		crc ^= uint32(v) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// programMapStreams 构造 MPEG-2 PS 的 Program Stream Map（含 CRC）。
func programMapStreams(streams []psStream) []byte {
	n := len(streams)
	m := []byte{0, 0, 1, 0xbc, 0, byte(10 + 4*n), 0xe0, 0xff, 0, 0, 0, byte(4 * n)}
	for _, s := range streams {
		m = append(m, s.streamType, s.streamID, 0, 0)
	}
	return binary.BigEndian.AppendUint32(m, crc32MPEG(m))
}

// appendPackHeader 追加 MPEG-2 PS pack header，SCR 使用 90kHz 时间戳。
func appendPackHeader(dst []byte, scr uint64) []byte {
	scr &= tsMask
	return append(dst,
		0, 0, 1, 0xba,
		0x44|byte(scr>>27)&0x38|byte(scr>>28)&0x03,
		byte(scr>>20),
		0x04|byte(scr>>12)&0xf8|byte(scr>>13)&0x03,
		byte(scr>>5),
		0x04|byte(scr<<3)&0xf8,
		0x01, 0x00, 0x0c, 0xe7, 0xf8,
	)
}

func psPackHeader(scr uint64) []byte { return appendPackHeader(make([]byte, 0, 14), scr) }

// 与 FFmpeg vob 输出一致的 MPEG-2 system header。
var psSystemHeader = []byte{0, 0, 1, 0xbb, 0, 9, 0x80, 0x06, 0x73, 0, 0x21, 0xff, 0xe2, 0xe0, 0xe6}

func appendTimestamp(dst []byte, t uint64, prefix byte) []byte {
	t &= tsMask
	return append(dst,
		prefix|byte(t>>29)&0x0e,
		byte(t>>22),
		byte(t>>14)&0xfe|1,
		byte(t>>7),
		byte(t<<1)|1,
	)
}

func appendPES(dst []byte, streamID byte, payload []byte, pts, dts uint64, hasDTS bool) []byte {
	optLen := 5
	flags := byte(0x80)
	ptsPrefix := byte(0x21)
	if hasDTS {
		optLen = 10
		flags = 0xc0
		ptsPrefix = 0x31
	}
	at := len(dst)
	dst = append(dst, 0, 0, 1, streamID, 0, 0, 0x80, flags, byte(optLen))
	dst = appendTimestamp(dst, pts, ptsPrefix)
	if hasDTS {
		dst = appendTimestamp(dst, dts, 0x11)
	}
	size := optLen + 3 + len(payload)
	if size > 0xffff {
		size = 0 // 视频 PES 允许长度为 0（不定长）
	}
	binary.BigEndian.PutUint16(dst[at+4:at+6], uint16(size))
	return append(dst, payload...)
}

func pesPacket(streamID byte, payload []byte, pts, dts uint64, hasDTS bool) []byte {
	return appendPES(make([]byte, 0, 14+len(payload)), streamID, payload, pts, dts, hasDTS)
}

func parseTimestamp(b []byte) uint64 {
	return uint64(b[0]&0x0e)<<29 | uint64(b[1])<<22 | uint64(b[2]&0xfe)<<14 | uint64(b[3])<<7 | uint64(b[4])>>1
}

// tsPES 是从 MPEG-TS 中还原出的一个 PES 包。
type tsPES struct {
	streamID       byte
	pts, dts       uint64
	hasPTS, hasDTS bool
	payload        []byte
}

type pesAssembler struct {
	buf    []byte
	parsed bool
	hdrLen int
	expect int
	stream byte
	pts    uint64
	dts    uint64
	hasPTS bool
	hasDTS bool
}

func (a *pesAssembler) reset() {
	a.parsed = false
	a.hdrLen = 0
	a.expect = 0
	a.stream = 0
	a.pts = 0
	a.dts = 0
	a.hasPTS = false
	a.hasDTS = false
}

func (a *pesAssembler) clear() {
	a.reset()
	a.buf = a.buf[:0]
}

func (a *pesAssembler) parseHeader() error {
	if a.parsed {
		return nil
	}
	if len(a.buf) < 9 {
		return nil
	}
	if a.buf[0] != 0 || a.buf[1] != 0 || a.buf[2] != 1 {
		return errors.New("PES 起始码无效")
	}
	hdrLen := 9 + int(a.buf[8])
	if len(a.buf) < hdrLen {
		return nil
	}
	a.stream = a.buf[3]
	pesLen := int(binary.BigEndian.Uint16(a.buf[4:6]))
	if pesLen == 0 {
		a.expect = 0
	} else {
		a.expect = 6 + pesLen
	}
	flags := a.buf[7]
	off := 9
	if flags&0x80 != 0 {
		a.pts = parseTimestamp(a.buf[off : off+5])
		a.hasPTS = true
		off += 5
	}
	if flags&0xc0 == 0xc0 {
		a.dts = parseTimestamp(a.buf[off : off+5])
		a.hasDTS = true
	}
	a.hdrLen = hdrLen
	a.parsed = true
	return nil
}

func (a *pesAssembler) emit(total int) tsPES {
	payload := append([]byte(nil), a.buf[a.hdrLen:total]...)
	p := tsPES{streamID: a.stream, pts: a.pts, dts: a.dts, hasPTS: a.hasPTS, hasDTS: a.hasDTS, payload: payload}
	rest := len(a.buf) - total
	if rest > 0 {
		copy(a.buf, a.buf[total:])
		a.buf = a.buf[:rest]
	} else {
		a.buf = a.buf[:0]
	}
	a.reset()
	return p
}

func (a *pesAssembler) append(payload []byte) ([]tsPES, error) {
	a.buf = append(a.buf, payload...)
	var out []tsPES
	for len(a.buf) > 0 {
		if err := a.parseHeader(); err != nil {
			return out, err
		}
		if !a.parsed || a.expect == 0 || len(a.buf) < a.expect {
			return out, nil
		}
		out = append(out, a.emit(a.expect))
	}
	return out, nil
}

// flush 在下一个 PUSI 到来时输出不定长视频 PES；未完成的音频 PES 丢弃。
func (a *pesAssembler) flush() []tsPES {
	if !a.parsed || a.expect > 0 && len(a.buf) < a.expect {
		a.clear()
		return nil
	}
	total := len(a.buf)
	if a.expect > 0 && a.expect < total {
		total = a.expect
	}
	p := a.emit(total)
	return []tsPES{p}
}

// tsDemuxer 解析 FFmpeg 输出到 pipe 的 MPEG-TS，取出音视频 PES。
type tsDemuxer struct {
	pmtPID               int
	videoPID, audioPID   int
	videoType, audioType byte
	havePMT              bool
	pes                  map[int]*pesAssembler
	onPES                func(pid int, p tsPES) error
}

func newTSDemuxer() *tsDemuxer {
	return &tsDemuxer{pes: make(map[int]*pesAssembler)}
}

func (d *tsDemuxer) feed(pkt []byte) error {
	if len(pkt) != tsPacketSize || pkt[0] != 0x47 {
		return errors.New("无效的 MPEG-TS 数据")
	}
	pid := int(pkt[1]&0x1f)<<8 | int(pkt[2])
	pusi := pkt[1]&0x40 != 0
	afc := (pkt[3] >> 4) & 3
	off := 4
	if afc == 0 || afc == 2 {
		return nil
	}
	if afc == 3 {
		if len(pkt) < 5 {
			return nil
		}
		off = 5 + int(pkt[4])
		if off >= len(pkt) {
			return nil
		}
	}
	payload := pkt[off:]
	if len(payload) == 0 {
		return nil
	}
	switch {
	case pid == 0:
		if pusi {
			return d.parsePAT(payload)
		}
	case d.pmtPID != 0 && pid == d.pmtPID:
		if pusi {
			return d.parsePMT(payload)
		}
	case pid == d.videoPID || pid == d.audioPID:
		a := d.pes[pid]
		if a == nil {
			a = &pesAssembler{}
			d.pes[pid] = a
		}
		if pusi {
			if err := d.emit(pid, a.flush()); err != nil {
				return err
			}
		}
		out, err := a.append(payload)
		if err != nil {
			return err
		}
		return d.emit(pid, out)
	}
	return nil
}

func (d *tsDemuxer) emit(pid int, list []tsPES) error {
	if d.onPES == nil {
		return nil
	}
	for _, p := range list {
		if err := d.onPES(pid, p); err != nil {
			return err
		}
	}
	return nil
}

func (d *tsDemuxer) parsePAT(payload []byte) error {
	if len(payload) < 1 {
		return nil
	}
	sec := payload[1:]
	if len(sec) < 12 || sec[0] != 0x00 {
		return nil
	}
	end := 3 + int(binary.BigEndian.Uint16(sec[1:3])&0x0fff)
	if end > len(sec) || end < 12 {
		return nil
	}
	for off := 8; off+4 <= end-4; off += 4 {
		if binary.BigEndian.Uint16(sec[off:off+2]) != 0 {
			d.pmtPID = int(binary.BigEndian.Uint16(sec[off+2:off+4]) & 0x1fff)
			return nil
		}
	}
	return nil
}

func (d *tsDemuxer) parsePMT(payload []byte) error {
	if len(payload) < 1 {
		return nil
	}
	sec := payload[1:]
	if len(sec) < 16 || sec[0] != 0x02 {
		return nil
	}
	end := 3 + int(binary.BigEndian.Uint16(sec[1:3])&0x0fff)
	if end > len(sec) || end < 16 {
		return nil
	}
	off := 12 + int(binary.BigEndian.Uint16(sec[10:12])&0x0fff)
	var vPID, aPID int
	var vType, aType byte
	var firstPID int
	var firstType byte
	for off+5 <= end-4 {
		st := sec[off]
		pid := int(binary.BigEndian.Uint16(sec[off+1:off+3]) & 0x1fff)
		esLen := int(binary.BigEndian.Uint16(sec[off+3:off+5]) & 0x0fff)
		off += 5 + esLen
		if firstPID == 0 {
			firstPID, firstType = pid, st
		}
		if vPID == 0 && (st == 0x1b || st == 0x24) {
			vPID, vType = pid, st
		} else if aPID == 0 {
			aPID, aType = pid, st
		}
	}
	if vPID == 0 {
		vPID, vType = firstPID, firstType
	}
	d.videoPID, d.videoType = vPID, vType
	d.audioPID, d.audioType = aPID, aType
	d.havePMT = true
	return nil
}

// tsTimeline 让重连后的 FFmpeg 会话沿用递增的 33 位时间戳。
type tsTimeline struct {
	started bool
	last    uint64
}

type psMuxer struct {
	codecs    codecInfo
	send      func([]byte, uint64) error
	pace      func(uint64) error
	tl        *tsTimeline
	streams   []psStream
	audio     []tsPES
	delta     uint64
	haveDelta bool
	pack      []byte
	mapHeader []byte
}

func newPSMuxer(codecs codecInfo, tl *tsTimeline, send func([]byte, uint64) error) *psMuxer {
	streams := []psStream{{streamType: codecs.video, streamID: 0xe0}}
	if codecs.audio != 0 {
		streams = append(streams, psStream{streamType: codecs.audio, streamID: 0xc0})
	}
	return &psMuxer{codecs: codecs, send: send, tl: tl, streams: streams, mapHeader: programMapStreams(streams)}
}

func (m *psMuxer) onAudio(p tsPES) error {
	if len(p.payload) == 0 {
		return nil
	}
	if len(m.audio) >= 500 {
		m.audio = m.audio[1:]
	}
	m.audio = append(m.audio, p)
	return nil
}

var errSourceSend = errors.New("媒体发送失败")

func (m *psMuxer) onVideo(p tsPES) error {
	if len(p.payload) == 0 {
		return nil
	}
	if !p.hasPTS && !p.hasDTS {
		return errors.New("直播流视频 PES 缺少时间戳")
	}
	first := p.pts
	if !p.hasPTS {
		first = p.dts
	}
	if !m.haveDelta {
		if m.tl.started {
			m.delta = (m.tl.last + 9000 - first) & tsMask
		}
		m.haveDelta = true
		m.tl.started = true
	}
	pts := (first + m.delta) & tsMask
	dts := pts
	if p.hasDTS {
		dts = (p.dts + m.delta) & tsMask
	}
	scr := dts
	if !p.hasDTS {
		scr = pts
	}
	if m.pace != nil {
		if err := m.pace(dts); err != nil {
			return err
		}
	}
	m.pack = m.pack[:0]
	m.pack = appendPackHeader(m.pack, scr)
	m.pack = append(m.pack, psSystemHeader...)
	m.pack = append(m.pack, m.mapHeader...)
	m.pack = appendPES(m.pack, 0xe0, p.payload, pts, dts, p.hasDTS)
	for _, a := range m.audio {
		apts := a.pts
		if !a.hasPTS {
			apts = a.dts
		}
		if !a.hasPTS && !a.hasDTS {
			continue
		}
		apts = (apts + m.delta) & tsMask
		m.pack = appendPES(m.pack, 0xc0, a.payload, apts, 0, false)
		if apts > m.tl.last {
			m.tl.last = apts
		}
	}
	m.audio = m.audio[:0]
	if pts > m.tl.last {
		m.tl.last = pts
	}
	if dts > m.tl.last {
		m.tl.last = dts
	}
	if err := m.send(m.pack, pts); err != nil {
		return errors.Join(errSourceSend, err)
	}
	return nil
}
