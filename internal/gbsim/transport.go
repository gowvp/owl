package gbsim

import (
	"bytes"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	maxSIPHeader = 64 << 10
	maxSIPBody   = 1 << 20
)

func (c *Config) normalizeTransport() error {
	switch c.Transport {
	case "":
		c.Transport = "UDP"
	case "UDP", "TCP":
	default:
		return errors.New("SIP 注册传输仅支持 UDP 或 TCP")
	}
	return nil
}

// sipStream retains incomplete data across polling deadlines, and emits
// exactly one SIP message at a time, including arbitrary binary body bytes.
type sipStream struct{ pending []byte }

func (s *sipStream) next() (string, error) {
	for bytes.HasPrefix(s.pending, []byte("\r\n")) {
		s.pending = s.pending[2:]
	}
	end := bytes.Index(s.pending, []byte("\r\n\r\n"))
	if end < 0 {
		if len(s.pending) > maxSIPHeader {
			return "", errors.New("SIP header too large")
		}
		return "", nil
	}
	if end > maxSIPHeader {
		return "", errors.New("SIP header too large")
	}
	size := -1
	for _, line := range strings.Split(string(s.pending[:end]), "\r\n")[1:] {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(key), "Content-Length") && !strings.EqualFold(strings.TrimSpace(key), "l") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 || n > maxSIPBody || size >= 0 {
			return "", errors.New("invalid SIP Content-Length")
		}
		size = n
	}
	if size < 0 {
		return "", errors.New("missing SIP Content-Length")
	}
	total := end + 4 + size
	if len(s.pending) < total {
		return "", nil
	}
	msg := string(s.pending[:total])
	s.pending = s.pending[total:]
	return msg, nil
}

func (d *Device) writeSIP(msg string) error {
	if err := d.conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	n, err := d.conn.Write([]byte(msg))
	if err == nil && n != len(msg) {
		return io.ErrShortWrite
	}
	return err
}

func addrIP(addr net.Addr) net.IP {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}
