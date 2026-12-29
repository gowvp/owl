package gbsim

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestTCPReconnectRegistersAgain(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	d, err := Start(Config{Server: ln.Addr().String(), Platform: "34010000002000000001", Device: "34010000001110000001", Transport: "TCP"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	accept := func() *net.TCPConn {
		t.Helper()
		ln.SetDeadline(time.Now().Add(5 * time.Second))
		c, e := ln.AcceptTCP()
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	readRegister := func(c net.Conn) string {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		p := sipStream{}
		b := make([]byte, 4096)
		for {
			n, e := c.Read(b)
			if e != nil {
				t.Fatal(e)
			}
			p.pending = append(p.pending, b[:n]...)
			msg, e := p.next()
			if e != nil {
				t.Fatal(e)
			}
			if msg != "" {
				if !strings.HasPrefix(msg, "REGISTER ") {
					t.Fatal(msg)
				}
				return msg
			}
		}
	}
	respond := func(c net.Conn, req string) {
		t.Helper()
		header := "SIP/2.0 200 OK\r\n"
		for _, line := range strings.Split(req, "\r\n") {
			if strings.HasPrefix(line, "Call-ID:") || strings.HasPrefix(line, "CSeq:") {
				header += line + "\r\n"
			}
		}
		if _, e := c.Write([]byte(header + "Content-Length: 0\r\n\r\n")); e != nil {
			t.Fatal(e)
		}
	}
	wait := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if d.State().Registered == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("registered not %t", want)
	}
	c := accept()
	first := readRegister(c)
	respond(c, first)
	wait(true)
	c.Close()
	wait(false)
	c2 := accept()
	defer c2.Close()
	second := readRegister(c2)
	if first == second {
		t.Fatal("reused register transaction")
	}
	respond(c2, second)
	wait(true)
	d.Close()
	bye := readRegister(c2)
	if !strings.Contains(bye, "Expires: 0") {
		t.Fatal("missing unregister")
	}
}

func TestUDPHeartbeatReconnect(t *testing.T) {
	p, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	d, err := Start(Config{Server: p.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	read := func() (string, *net.UDPAddr) {
		t.Helper()
		p.SetReadDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 8192)
		n, a, e := p.ReadFromUDP(b)
		if e != nil {
			t.Fatal(e)
		}
		return string(b[:n]), a
	}
	respond := func(req string, a *net.UDPAddr) {
		t.Helper()
		h := "SIP/2.0 200 OK\r\n"
		for _, line := range strings.Split(req, "\r\n") {
			if strings.HasPrefix(line, "Call-ID:") || strings.HasPrefix(line, "CSeq:") {
				h += line + "\r\n"
			}
		}
		_, e := p.WriteToUDP([]byte(h+"Content-Length: 0\r\n\r\n"), a)
		if e != nil {
			t.Fatal(e)
		}
	}
	wait := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if d.State().Registered == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("registered not %t", want)
	}
	first, a := read()
	respond(first, a)
	wait(true)
	for range 3 {
		d.mu.Lock()
		d.nextBeat = time.Now()
		d.mu.Unlock()
		beat, _ := read()
		if !strings.Contains(beat, "<CmdType>Keepalive</CmdType>") {
			t.Fatal(beat)
		}
	}
	// Three unanswered keepalives, at the next heartbeat deadline reconnect.
	d.mu.Lock()
	d.nextBeat = time.Now()
	d.mu.Unlock()
	wait(false)
	fresh, a2 := read()
	if !strings.HasPrefix(fresh, "REGISTER ") || first == fresh {
		t.Fatalf("no new REGISTER: %s", fresh)
	}
	respond(fresh, a2)
	wait(true)
	d.Close()
	bye, _ := read()
	if !strings.Contains(bye, "Expires: 0") {
		t.Fatal(bye)
	}
}
