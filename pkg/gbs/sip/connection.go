package sip

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"
)

// Packet Packet
type Packet struct {
	reader     *bufio.Reader
	raddr      net.Addr
	bodylength int
	conn       Connection
}

func newPacket(data []byte, raddr net.Addr, conn Connection) Packet {
	slog.Debug("receive new packet,from:", "raddr", raddr.String(), "data", string(data))
	return Packet{
		reader:     bufio.NewReader(bytes.NewReader(data)),
		raddr:      raddr,
		bodylength: getBodyLength(data),
		conn:       conn,
	}
}

func (p *Packet) nextLine() (string, error) {
	str, err := p.reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	// Trim the newline characters
	str = strings.TrimSuffix(str, "\r\n")
	str = strings.TrimSuffix(str, "\n")
	return str, nil
}

func (p *Packet) bodyLength() int {
	return p.bodylength
}

func (p *Packet) getBody() ([]byte, error) {
	if p.bodyLength() < 1 {
		return []byte{}, nil
	}
	body := make([]byte, p.bodylength)
	if p.bodylength > 0 {
		n, err := io.ReadFull(p.reader, body)
		if err != nil && err != io.ErrUnexpectedEOF {
			return body, err
		}
		if n != p.bodylength {
			// logrus.Warningf("body length err,%d!=%d,body:%s", n, p.bodylength, string(body))
			return body[:n], nil
		}
	}
	return body, nil
}

// Connection Wrapper around net.Conn.
type Connection interface {
	net.Conn
	Network() string
	// String() string
	ReadFrom(buf []byte) (num int, raddr net.Addr, err error)
	WriteTo(buf []byte, raddr net.Addr) (num int, err error)
}

// Connection implementation.
type connection struct {
	baseConn net.Conn
	laddr    net.Addr
	raddr    net.Addr
	// mu       sync.RWMutex
	logKey      string
	writePermit chan struct{}
}

func NewUDPConnection(baseConn net.Conn) Connection {
	conn := &connection{
		baseConn:    baseConn,
		laddr:       baseConn.LocalAddr(),
		raddr:       baseConn.RemoteAddr(),
		logKey:      "udp ",
		writePermit: make(chan struct{}, 1),
	}
	return conn
}

func NewTCPConnection(baseConn net.Conn) Connection {
	conn := &connection{
		baseConn:    baseConn,
		laddr:       baseConn.LocalAddr(),
		raddr:       baseConn.RemoteAddr(),
		logKey:      "tcp ",
		writePermit: make(chan struct{}, 1),
	}
	return conn
}

func (conn *connection) Read(buf []byte) (int, error) {
	var (
		num int
		err error
	)

	num, err = conn.baseConn.Read(buf)
	if err != nil {
		return num, err
		//  NewError(err, conn.logKey, "read", conn.baseConn.LocalAddr().String())
	}
	return num, err
}

func (conn *connection) ReadFrom(buf []byte) (num int, raddr net.Addr, err error) {
	num, raddr, err = conn.baseConn.(net.PacketConn).ReadFrom(buf)
	if err != nil {
		return num, raddr, err
		//  NewError(err, conn.logKey, "readfrom", conn.baseConn.LocalAddr().String(), raddr.String())
	}
	// logrus.Tracef("readFrom %d , %s -> %s \n %s", num, raddr, conn.LocalAddr(), string(buf[:num]))
	return num, raddr, err
}

// 所有写操作共用许可；仅当前写者可设置临时写截止，避免污染其他 SIP 消息。
func (conn *connection) Write(buf []byte) (int, error) {
	return conn.writeContext(context.Background(), buf, nil, true)
}
func (conn *connection) WriteTo(buf []byte, addr net.Addr) (int, error) {
	return conn.writeContext(context.Background(), buf, addr, false)
}
func (conn *connection) WriteToContext(ctx context.Context, buf []byte, addr net.Addr) (int, error) {
	return conn.writeContext(ctx, buf, addr, false)
}
func (conn *connection) writeContext(ctx context.Context, buf []byte, addr net.Addr, direct bool) (int, error) {
	select {
	case conn.writePermit <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	defer func() { <-conn.writePermit }()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.baseConn.SetWriteDeadline(deadline); err != nil {
			return 0, err
		}
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { _ = conn.baseConn.SetWriteDeadline(time.Now()); close(done) })
		defer func() {
			if !stop() {
				<-done
			}
			_ = conn.baseConn.SetWriteDeadline(time.Time{})
		}()
	}
	if direct || conn.Network() == "tcp" {
		return conn.baseConn.Write(buf)
	}
	return conn.baseConn.(net.PacketConn).WriteTo(buf, addr)
}

func (conn *connection) LocalAddr() net.Addr {
	return conn.baseConn.LocalAddr()
}

func (conn *connection) RemoteAddr() net.Addr {
	return conn.baseConn.RemoteAddr()
}

func (conn *connection) Close() error {
	err := conn.baseConn.Close()
	if err != nil {
		return NewError(err, conn.logKey, "close", conn.baseConn.LocalAddr().String(), conn.baseConn.RemoteAddr().String())
	}
	return nil
}

func (conn *connection) Network() string {
	return conn.baseConn.LocalAddr().Network()
}

func (conn *connection) SetDeadline(t time.Time) error {
	return conn.baseConn.SetDeadline(t)
}

func (conn *connection) SetReadDeadline(t time.Time) error {
	return conn.baseConn.SetReadDeadline(t)
}

func (conn *connection) SetWriteDeadline(t time.Time) error {
	return conn.baseConn.SetWriteDeadline(t)
}
