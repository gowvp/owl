package gbsim

import (
	"errors"
	"math"
	"net/netip"
	"strconv"
	"strings"
)

type mediaOffer struct {
	addr            netip.Addr
	port            int
	proto           string
	pt              byte
	session, timing string
	sub, passive    bool
	ssrc            uint32
	downloadSpeed   float64
}
type mediaSection struct {
	kind, proto, addr, setup, downloadSpeed string
	port                                    int
	payloads                                []byte
	maps                                    map[byte]string
	sub                                     bool
}

// parseMediaOffer reads only the session and selected video transport fields
// needed to send PS. Other media sections and unrelated attributes must not
// override the chosen video's destination or negotiated payload.
func parseMediaOffer(body string) (mediaOffer, error) {
	var result mediaOffer
	var session mediaSection
	var sections []*mediaSection
	current := &session
	for raw := range strings.SplitSeq(body, "\n") {
		line := strings.TrimSpace(raw)
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "s":
			if current == &session {
				result.session = value
			}
		case "t":
			if current == &session {
				result.timing = value
			}
		case "m":
			fields := strings.Fields(value)
			current = new(mediaSection)
			sections = append(sections, current)
			if len(fields) < 4 {
				continue
			}
			current.kind = strings.ToLower(fields[0])
			current.proto = strings.ToUpper(fields[2])
			port, _, _ := strings.Cut(fields[1], "/")
			current.port, _ = strconv.Atoi(port)
			for _, f := range fields[3:] {
				if pt, e := strconv.ParseUint(f, 10, 7); e == nil {
					current.payloads = append(current.payloads, byte(pt))
				}
			}
		case "c":
			fields := strings.Fields(value)
			if len(fields) == 3 && strings.EqualFold(fields[0], "IN") && strings.EqualFold(fields[1], "IP4") {
				current.addr = fields[2]
			} else {
				current.addr = "invalid"
			}
		case "a":
			attr, v, _ := strings.Cut(value, ":")
			switch strings.ToLower(attr) {
			case "setup":
				current.setup = strings.ToLower(strings.TrimSpace(v))
			case "downloadspeed":
				current.downloadSpeed = strings.TrimSpace(v)
			case "streamnumber", "stream":
				if strings.TrimSpace(v) == "1" {
					current.sub = true
				}
			case "rtpmap":
				fields := strings.Fields(v)
				if len(fields) != 2 {
					continue
				}
				if pt, e := strconv.ParseUint(fields[0], 10, 7); e == nil {
					if current.maps == nil {
						current.maps = make(map[byte]string)
					}
					current.maps[byte(pt)] = strings.ToLower(fields[1])
				}
			}
		case "y":
			if n, e := strconv.ParseUint(strings.TrimSpace(value), 10, 32); e == nil {
				result.ssrc = uint32(n)
			}
		}
	}

	var rejected error = errors.New("SDP 没有有效的视频媒体描述")
	for _, m := range sections {
		if m.kind != "video" {
			continue
		}
		if m.port < 1 || m.port > 65535 {
			rejected = errors.New("SDP 视频收流端口无效")
			continue
		}
		if m.proto != "RTP/AVP" && m.proto != "TCP/RTP/AVP" {
			rejected = errors.New("SDP 视频 RTP 传输协议不支持")
			continue
		}
		addr := m.addr
		if addr == "" {
			addr = session.addr
		}
		ip, err := netip.ParseAddr(addr)
		if err != nil || !ip.Is4() || (!ip.IsGlobalUnicast() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast()) || ip.As4()[0] == 0 {
			rejected = errors.New("SDP 视频收流地址不是有效 IPv4 单播地址")
			continue
		}
		setup := m.setup
		if setup == "" {
			setup = session.setup
		}

		getMap := func(pt byte) string {
			if mapping, ok := m.maps[pt]; ok {
				return mapping
			}
			return session.maps[pt]
		}
		// Prefer an explicit PS/90000 mapping even when it is not the first
		// offering or PT 96. When a device/platform omits rtpmap, advertise PS
		// with a valid offered, unmapped PT; do not overwrite another codec.
		var selected *byte
		for _, pt := range m.payloads {
			if getMap(pt) == "ps/90000" {
				selected = new(pt)
				break
			}
		}
		if selected == nil {
			for _, pt := range m.payloads {
				if pt >= 96 && getMap(pt) == "" {
					selected = new(pt)
					break
				}
			}
		}
		if selected == nil {
			for _, pt := range m.payloads {
				if getMap(pt) == "" {
					selected = new(pt)
					break
				}
			}
		}
		if selected == nil {
			rejected = errors.New("SDP 视频没有可用于 PS 的 RTP 负载类型")
			continue
		}
		// Default to 1x so short recordings do not finish before a platform
		// starts its recorder. Honor an explicit historical download speed.
		result.downloadSpeed = 1
		if strings.EqualFold(result.session, "Download") {
			v := m.downloadSpeed
			if v == "" {
				v = session.downloadSpeed
			}
			if v != "" {
				speed, e := strconv.ParseFloat(v, 64)
				if e != nil || math.IsNaN(speed) || math.IsInf(speed, 0) || speed < 0.25 || speed > 8 {
					rejected = errors.New("SDP 下载倍速无效")
					continue
				}
				result.downloadSpeed = speed
			}
		}
		result.addr = ip
		result.port = m.port
		result.proto = m.proto
		result.passive = m.proto == "TCP/RTP/AVP" && setup == "active"
		result.pt = *selected
		result.sub = m.sub || session.sub
		return result, nil
	}
	return result, rejected
}
