package gbsim

// The private FFmpeg transport is MPEG-TS with exactly two fixed PIDs. Unlike
// VOB sectors, a TS PES begins at an access-unit boundary and has the original
// 90kHz PTS/DTS. This reader is not a general-purpose transport-stream demuxer.
import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
)

const (
	tsPacketSize  = 188
	tsVideoPID    = 256
	tsAudioPID    = 257
	tsPMTPID      = 4096
	maxAccessUnit = 16 << 20
	maxMuxQueue   = 32 << 20
	ptsMod        = int64(1) << 33
)

type accessUnit struct {
	data       []byte
	pts, dts   int64
	audio, key bool
}
type tsProgram struct {
	video byte
	audio bool
}
type tsPES struct {
	data   []byte
	size   int
	key    bool
	cc     byte
	active bool
}

func parsePMT(payload []byte) (tsProgram, error) {
	var p tsProgram
	if len(payload) < 1 {
		return p, errors.New("empty PMT")
	}
	offset := 1 + int(payload[0])
	if offset+12 > len(payload) {
		return p, errors.New("short PMT")
	}
	s := payload[offset:]
	if s[0] != 2 {
		return p, errors.New("invalid PMT")
	}
	end := 3 + int(binary.BigEndian.Uint16(s[1:3])&0xfff) - 4
	i := 12 + int(binary.BigEndian.Uint16(s[10:12])&0xfff)
	if end > len(s) || i > end {
		return p, errors.New("truncated PMT")
	}
	for i < end {
		if end-i < 5 {
			return p, errors.New("short PMT stream")
		}
		typ := s[i]
		pid := binary.BigEndian.Uint16(s[i+1:i+3]) & 0x1fff
		size := 5 + int(binary.BigEndian.Uint16(s[i+3:i+5])&0xfff)
		if i+size > end {
			return p, errors.New("short PMT descriptors")
		}
		switch pid {
		case tsVideoPID:
			if typ != 0x1b && typ != 0x24 {
				return p, errors.New("unexpected video codec")
			}
			p.video = typ
		case tsAudioPID:
			// FFmpeg MPEG-TS uses private data for PCMA. We select this PID
			// only because the command explicitly transcodes source audio to PCMA.
			if typ != 0x06 {
				return p, errors.New("unexpected audio codec")
			}
			p.audio = true
		default:
			return p, errors.New("unexpected PMT stream")
		}
		i += size
	}
	if p.video == 0 {
		return p, errors.New("missing video PMT stream")
	}
	return p, nil
}

func readPESClock(b []byte, prefix byte) (int64, error) {
	if len(b) < 5 || b[0]>>4 != prefix || b[0]&1 == 0 || b[2]&1 == 0 || b[4]&1 == 0 {
		return 0, errors.New("invalid PES clock")
	}
	return int64(b[0]&14)<<29 | int64(b[1])<<22 | int64(b[2]&254)<<14 | int64(b[3])<<7 | int64(b[4])>>1, nil
}
func unwrapClock(raw, reference int64) int64 {
	base := reference &^ (ptsMod - 1)
	candidate := base | raw
	if candidate-reference > ptsMod/2 {
		candidate -= ptsMod
	}
	if reference-candidate > ptsMod/2 {
		candidate += ptsMod
	}
	return candidate
}

func (p *tsPES) unit(audio bool, reference int64) (accessUnit, error) {
	var a accessUnit
	b := p.data
	if len(b) < 14 || !bytes.HasPrefix(b, []byte{0, 0, 1}) || b[6]&0xc0 != 0x80 {
		return a, errors.New("invalid PES")
	}
	if audio && b[3] != 0xbd || !audio && b[3]&0xf0 != 0xe0 {
		return a, errors.New("unexpected PES stream id")
	}
	end := 9 + int(b[8])
	if end > len(b) || end < 14 {
		return a, errors.New("short PES clock")
	}
	flag := b[7] >> 6
	if flag != 2 && flag != 3 {
		return a, errors.New("PES without PTS")
	}
	pts, err := readPESClock(b[9:end], flag)
	if err != nil {
		return a, err
	}
	dts := pts
	if flag == 3 {
		if end < 19 {
			return a, errors.New("PES without DTS")
		}
		dts, err = readPESClock(b[14:end], 1)
		if err != nil {
			return a, err
		}
	}
	if len(b) == end {
		return a, errors.New("empty PES")
	}
	dts = unwrapClock(dts, reference)
	pts = unwrapClock(pts, dts)
	return accessUnit{data: b[end:], pts: pts, dts: dts, audio: audio, key: p.key}, nil
}

// Read TS from the trusted local muxer, validating fixed-PID PMT, continuity,
// PES boundaries and timestamps. A zero video PES length is legal when an AU
// exceeds 65535 bytes. The private FFmpeg muxer writes a complete PES
// contiguously (except PSI/PCR packets); the next elementary-stream PUSI
// therefore closes a zero-length PES, even for different PIDs. This avoids
// holding a large video AU until the next slow video frame.
func readTransport(r io.Reader, onProgram func(tsProgram) error, emit func(accessUnit) error) error {
	var packet [tsPacketSize]byte
	var states [2]tsPES
	var program tsProgram
	var ref int64
	haveRef := false
	finish := func(p *tsPES, audio bool) error {
		if !p.active {
			return nil
		}
		if p.size > 0 && len(p.data) != p.size {
			return errors.New("incomplete PES")
		}
		if !haveRef {
			// First encoded DTS is normalized nonnegative by FFmpeg.
			ref = ptsMod / 2
		}
		a, err := p.unit(audio, ref)
		if err != nil {
			return err
		}
		if !haveRef || a.dts > ref {
			ref = a.dts
			haveRef = true
		}
		p.active = false
		p.data = nil
		return emit(a)
	}
	for {
		_, err := io.ReadFull(r, packet[:])
		if errors.Is(err, io.EOF) {
			for i := range states {
				if e := finish(&states[i], i == 1); e != nil {
					return e
				}
			}
			return nil
		}
		if err != nil {
			return err
		}
		if packet[0] != 0x47 || packet[1]&0x80 != 0 || packet[3]&0xc0 != 0 {
			return errors.New("invalid TS packet")
		}
		pid := int(binary.BigEndian.Uint16(packet[1:3]) & 0x1fff)
		if pid != tsPMTPID && pid != tsVideoPID && pid != tsAudioPID {
			continue
		}
		start := packet[1]&0x40 != 0
		control := packet[3] >> 4 & 3
		off := 4
		key := false
		if control&2 != 0 {
			n := int(packet[4])
			off += n + 1
			if off > len(packet) {
				return errors.New("invalid TS adaptation")
			}
			key = n > 0 && packet[5]&0x40 != 0
		}
		if control&1 == 0 || off == len(packet) {
			continue
		}
		payload := packet[off:]
		if pid == tsPMTPID {
			if !start {
				return errors.New("unexpected split PMT")
			}
			next, e := parsePMT(payload)
			if e != nil {
				return e
			}
			if program.video != 0 && program != next {
				return errors.New("PMT changed during playback")
			}
			if program.video == 0 {
				program = next
				if e := onProgram(program); e != nil {
					return e
				}
			}
			continue
		}
		if program.video == 0 || pid == tsAudioPID && !program.audio {
			return errors.New("PES before PMT")
		}
		i := 0
		if pid == tsAudioPID {
			i = 1
		}
		p := &states[i]
		cc := packet[3] & 15
		if start {
			if other := &states[1-i]; other.active && other.size == 0 {
				if e := finish(other, i == 0); e != nil {
					return e
				}
			}
			if e := finish(p, i == 1); e != nil {
				return e
			}
			if len(payload) < 6 || !bytes.HasPrefix(payload, []byte{0, 0, 1}) {
				return errors.New("short PES start")
			}
			p.active = true
			p.key = key
			p.size = int(binary.BigEndian.Uint16(payload[4:6]))
			if p.size > 0 {
				p.size += 6
			}
		} else {
			if !p.active {
				return errors.New("unexpected PES continuation")
			}
			if cc != (p.cc+1)&15 {
				return errors.New("TS continuity error")
			}
		}
		p.cc = cc
		if len(p.data)+len(payload) > maxAccessUnit {
			return errors.New("PES access unit too large")
		}
		if p.size > 0 {
			needed := p.size - len(p.data)
			if len(payload) > needed {
				payload = payload[:needed]
			}
		}
		p.data = append(p.data, payload...)
		if p.size > 0 && len(p.data) == p.size {
			if e := finish(p, i == 1); e != nil {
				return e
			}
		}
	}
}

// A short DTS reorder queue accounts for FFmpeg's independent audio PES buffering.
// Normal audio/video output has one lookahead per stream; a sparse track cannot
// indefinitely stall the other. Timestamp values themselves are never changed.
type accessQueue struct {
	pending []accessUnit
	bytes   int
	audio   bool
	last    int64
	emit    func(accessUnit) error
}

func (q *accessQueue) write(a accessUnit) error {
	if !q.audio {
		return q.emit(a)
	}
	q.pending = append(q.pending, a)
	q.bytes += len(a.data)
	slices.SortStableFunc(q.pending, func(x, y accessUnit) int { return cmp.Compare(x.dts, y.dts) })
	for len(q.pending) > 0 {
		first, last := q.pending[0], q.pending[len(q.pending)-1]
		both := false
		for _, p := range q.pending[1:] {
			if p.audio != first.audio {
				both = true
				break
			}
		}
		if !both && last.dts-first.dts < 22500 && q.bytes < maxMuxQueue {
			return nil
		}
		if err := q.pop(); err != nil {
			return err
		}
	}
	return nil
}
func (q *accessQueue) pop() error {
	a := q.pending[0]
	if a.dts < q.last {
		return fmt.Errorf("TS DTS order exceeded interleave window: %d < %d", a.dts, q.last)
	}
	q.last = a.dts
	q.bytes -= len(a.data)
	q.pending[0] = accessUnit{}
	q.pending = q.pending[1:]
	return q.emit(a)
}
func (q *accessQueue) flush() error {
	for len(q.pending) > 0 {
		if err := q.pop(); err != nil {
			return err
		}
	}
	return nil
}
