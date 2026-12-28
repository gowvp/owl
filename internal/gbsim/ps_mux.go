package gbsim

import "encoding/binary"

// One independent PS/RTP timestamp per complete encoded AU. Large AUs use
// continuation PES packets with no duplicate timestamp. The pack SCR follows
// the decode clock (not the reordered presentation clock).
type psMux struct {
	codec  byte
	audio  bool
	frames uint64
}

func putPESClock(b []byte, prefix byte, t int64) []byte {
	t &= ptsMod - 1
	return append(b, prefix|byte(t>>29)&14|1, byte(t>>22), byte(t>>14)&254|1, byte(t>>7), byte(t<<1)&254|1)
}
func (m *psMux) pack(a accessUnit) []byte {
	scr := uint64(max(a.dts-3600, 0))
	p := make([]byte, 0, len(a.data)+128)
	p = append(p, 0, 0, 1, 0xba, 0x44|byte(scr>>27)&0x38|byte(scr>>28)&3, byte(scr>>20), 4|byte(scr>>12)&0xf8|byte(scr>>13)&3, byte(scr>>5), 4|byte(scr<<3), 1, 0, 0x13, 0x8b, 0xf8)
	if m.frames == 0 || a.key || m.frames%30 == 0 && !a.audio {
		// MPEG-2 system header, video E0 and (optionally) PCMA C0 buffers.
		p = append(p, 0, 0, 1, 0xbb, 0, 9, 0x80, 0xcc, 0xf5, 0x00, 0x21, 0x7f, 0xe0, 0xe1, 0x90)
		if m.audio {
			p[len(p)-10] = 12 // system header length: fixed six plus two stream triples
			p[len(p)-6] |= 4  // audio_bound=1
			p = append(p, 0xc0, 0xc0, 32)
		}
		p = append(p, programMap(m.codec, 0xe0, m.audio)...)
	}
	m.frames++
	sid := byte(0xe0)
	if a.audio {
		sid = 0xc0
	}
	first := true
	for len(a.data) > 0 {
		hdr := 0
		if first {
			hdr = 5
			if a.pts != a.dts {
				hdr = 10
			}
		}
		n := min(len(a.data), 0xff80-3-hdr)
		p = append(p, 0, 0, 1, sid)
		p = binary.BigEndian.AppendUint16(p, uint16(n+3+hdr))
		flags := byte(0x80)
		if first {
			flags |= 4
		}
		clockFlags := byte(0)
		if hdr == 5 {
			clockFlags = 0x80
		}
		if hdr == 10 {
			clockFlags = 0xc0
		}
		p = append(p, flags, clockFlags, byte(hdr))
		if hdr == 5 {
			p = putPESClock(p, 0x20, a.pts)
		}
		if hdr == 10 {
			p = putPESClock(p, 0x30, a.pts)
			p = putPESClock(p, 0x10, a.dts)
		}
		p = append(p, a.data[:n]...)
		a.data = a.data[n:]
		first = false
	}
	return p
}
