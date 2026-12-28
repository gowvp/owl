package gbsim

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The version selection changes only the advertised version; both devices
// execute the same SIP commands and return the same manufacturer/model metadata.
func TestAdvertisedVersionOverUDP(t *testing.T) {
	for _, tc := range []struct{ version, wire string }{
		{"2022", "3.0"}, {"2016", "2.0"}, {"2011", "1.0"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = platform.Close() })
			const id = "34010000001110000001"
			cfg := Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: id, Version: tc.version}
			dev, err := Start(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(dev.Close)
			read := func() (string, *net.UDPAddr) {
				t.Helper()
				if err := platform.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, 8192)
				n, addr, err := platform.ReadFromUDP(buf)
				if err != nil {
					t.Fatal(err)
				}
				got := string(buf[:n])
				if strings.Count(got, "\r\nX-GB-Ver: "+tc.wire+"\r\n") != 1 {
					t.Errorf("unexpected GB version in SIP packet: %s", got)
				}
				return got, addr
			}
			reg, addr := read()
			if !strings.HasPrefix(reg, "REGISTER ") {
				t.Fatalf("unexpected first request: %s", reg)
			}
			_, headers, _ := strings.Cut(reg, "\r\n")
			if _, err = platform.WriteToUDP([]byte("SIP/2.0 200 OK\r\n"+headers), addr); err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{"DeviceInfo", "Catalog"} {
				body := fmt.Sprintf("<Query><CmdType>%s</CmdType><SN>1</SN><DeviceID>%s</DeviceID></Query>", command, id)
				query := fmt.Sprintf("MESSAGE sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 1 MESSAGE\r\nContent-Length: %d\r\n\r\n%s", id, command, len(body), body)
				if _, err = platform.WriteToUDP([]byte(query), addr); err != nil {
					t.Fatal(err)
				}
				ack, _ := read()
				if !strings.HasPrefix(ack, "SIP/2.0 200 OK") {
					t.Fatalf("unexpected response: %s", ack)
				}
				msg, _ := read()
				for _, want := range []string{"<CmdType>" + command + "</CmdType>", "<Manufacturer>GoWVP</Manufacturer>", "<Model>owl</Model>"} {
					if !strings.Contains(msg, want) {
						t.Errorf("%s missing %s: %s", command, want, msg)
					}
				}
			}
		})
	}
}

// Version changes are rejected while the simulator is running: no renewal
// REGISTER is emitted. Stopping and selecting another year affects only the
// next registration, and the persisted value survives reopening.
func TestVersionChangeRequiresStop(t *testing.T) {
	platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = platform.Close() })
	cfg := Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001", Version: "2016"}
	s, err := OpenSession(filepath.Join(t.TempDir(), "simulator.toml"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	dev, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.device = dev
	read := func() (string, *net.UDPAddr) {
		t.Helper()
		if err := platform.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 8192)
		n, addr, err := platform.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n]), addr
	}
	reg, addr := read()
	if !strings.Contains(reg, "X-GB-Ver: 2.0\r\n") {
		t.Fatal(reg)
	}
	_, headers, _ := strings.Cut(reg, "\r\n")
	if _, err := platform.WriteToUDP([]byte("SIP/2.0 200 OK\r\n"+headers), addr); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); !dev.State().Registered && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	if !dev.State().Registered {
		t.Fatal("registration did not complete")
	}
	if err := s.SetVersion("2022"); err == nil || s.Status().Config.Version != "2016" {
		t.Fatal("running version change was unexpectedly accepted")
	}
	if err := platform.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n, _, err := platform.ReadFromUDP(make([]byte, 8192)); n != 0 || err == nil {
		t.Fatal("unexpected SIP packet after rejected change")
	}
	s.Stop()
	unregister, _ := read()
	if !strings.Contains(unregister, "Expires: 0\r\n") || !strings.Contains(unregister, "X-GB-Ver: 2.0\r\n") {
		t.Fatalf("unexpected deregistration: %s", unregister)
	}
	if err := s.SetVersion("2022"); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSession(s.path, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	if reopened.Status().Config.Version != "2022" {
		t.Fatal("new version was not persisted")
	}
	second, err := Start(reopened.Status().Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	next, _ := read()
	if !strings.Contains(next, "X-GB-Ver: 3.0\r\n") {
		t.Fatal(next)
	}
}
