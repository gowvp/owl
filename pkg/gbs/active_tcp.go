package gbs

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// activeRTPAnswer extracts only the selected video media endpoint; audio
// connection attributes cannot override it. The remote must offer passive
// TCP explicitly. Only an authenticated registered peer's response to our
// INVITE may be used; restrict special/private address redirection as well.
func activeRTPAnswer(body string, peer net.Addr) (string, int, error) {
	type section struct {
		kind, proto, addr, setup string
		port                     int
	}
	if len(body) > 65536 {
		return "", 0, errors.New("SDP too large")
	}
	var session section
	var media []*section
	current := &session
	for raw := range strings.SplitSeq(body, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "m":
			fields := strings.Fields(value)
			current = new(section)
			media = append(media, current)
			if len(fields) < 4 {
				continue
			}
			current.kind = strings.ToLower(fields[0])
			current.proto = strings.ToUpper(fields[2])
			p, _, _ := strings.Cut(fields[1], "/")
			current.port, _ = strconv.Atoi(p)
		case "c":
			fields := strings.Fields(value)
			if len(fields) == 3 && strings.EqualFold(fields[0], "IN") && strings.EqualFold(fields[1], "IP4") {
				current.addr = fields[2]
			} else {
				current.addr = "invalid"
			}
		case "a":
			attr, v, _ := strings.Cut(value, ":")
			if strings.EqualFold(attr, "setup") {
				current.setup = strings.ToLower(strings.TrimSpace(v))
			}
		}
	}
	for _, m := range media {
		if m.kind != "video" || m.proto != "TCP/RTP/AVP" || m.port <= 9 || m.port > 65535 {
			continue
		}
		setup := m.setup
		if setup == "" {
			setup = session.setup
		}
		if setup != "passive" {
			continue
		}
		address := m.addr
		if address == "" {
			address = session.addr
		}
		ip, err := netip.ParseAddr(address)
		if err != nil || !allowedRTPPeer(ip, peer) {
			continue
		}
		return ip.String(), m.port, nil
	}
	return "", 0, errors.New("SDP 未提供可连接的 TCP 被动视频地址")
}

func allowedRTPPeer(ip netip.Addr, peer net.Addr) bool {
	if peer == nil || !ip.Is4() || ip.As4()[0] == 0 || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) {
		return false
	}
	host, _, err := net.SplitHostPort(peer.String())
	if err != nil {
		return false
	}
	from, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	from = from.Unmap()
	if ip.IsLoopback() {
		return from.IsLoopback()
	}
	// Registered LAN peers may have separate video interfaces/subnets. Public
	// peers must not direct the media node into private or shared carrier ranges.
	shared := netip.MustParsePrefix("100.64.0.0/10")
	if ip.IsPrivate() || shared.Contains(ip) {
		return from.IsPrivate() || from.IsLoopback() || shared.Contains(from)
	}
	return ip.As4()[0] < 240
}
