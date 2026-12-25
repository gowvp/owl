package gbsim

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// TestTraceSIPPeer drives the actual UDP sender and receiver, including Digest
// retry and arbitrary peer headers/bodies. No credential or raw message may
// reach the existing UI-facing Log field.
func TestTraceSIPPeer(t *testing.T) {
	platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer platform.Close()
	const password = "local-password-secret"
	const nonce = "nonce-must-not-log"
	const sensitive = "raw-peer-value-must-not-log"
	d, err := Start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	read := func() (string, *net.UDPAddr) {
		_ = platform.SetReadDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 8192)
		n, a, e := platform.ReadFromUDP(b)
		if e != nil {
			t.Fatal(e)
		}
		return string(b[:n]), a
	}
	respond := func(reg, status, extra string, addr *net.UDPAddr) {
		_, head, _ := strings.Cut(reg, "\r\n")
		head, _, _ = strings.Cut(head, "\r\n\r\n")
		if _, err := platform.WriteToUDP([]byte("SIP/2.0 "+status+"\r\n"+head+"\r\n"+extra+"\r\n"), addr); err != nil {
			t.Fatal(err)
		}
	}
	reg, addr := read()
	respond(reg, "401 Unauthorized", "WWW-Authenticate: Digest realm=\"test\", nonce=\""+nonce+"\", algorithm=MD5\r\n", addr)
	retry, _ := read()
	if !strings.Contains(retry, "Authorization: Digest") {
		t.Fatal("no Digest retry")
	}
	respond(retry, "200 OK", "", addr)
	waitTrace := func(want string) string {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			l := strings.Join(d.State().Log, "\n")
			if strings.Contains(l, want) {
				return l
			}
		}
		t.Fatalf("missing %q in %v", want, d.State().Log)
		return ""
	}
	waitTrace("SIP ← 200 REGISTER")
	body := fmt.Sprintf("<Query><CmdType>%s</CmdType><SN>1</SN><DeviceID>34010000001110000001</DeviceID><PTZCmd>%s</PTZCmd></Query>", sensitive, sensitive)
	msg := fmt.Sprintf("MESSAGE sip:34010000001110000001@127.0.0.1 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 7 MESSAGE\r\nAuthorization: %s\r\nContent-Length: %d\r\n\r\n%s", sensitive, sensitive, len(body), body)
	if _, err := platform.WriteToUDP([]byte(msg), addr); err != nil {
		t.Fatal(err)
	}
	reply, _ := read()
	if !strings.HasPrefix(reply, "SIP/2.0 200 OK") {
		t.Fatalf("wrong response: %s", reply)
	}
	log := waitTrace("SIP → 200 MESSAGE")
	for _, want := range []string{"SIP → REGISTER", "SIP ← 401 REGISTER", "SIP ← 200 REGISTER", "SIP ← MESSAGE", "CSeq=7"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q in %s", want, log)
		}
	}
	for _, secret := range []string{password, nonce, sensitive, "Authorization:", "WWW-Authenticate:", "<PTZCmd>"} {
		if strings.Contains(log, secret) {
			t.Errorf("diagnostic leaked %q", secret)
		}
	}
}

func TestTraceBounded(t *testing.T) {
	d := &Device{}
	for i := range 120 {
		d.log("diagnostic %d", i)
	}
	logs := d.State().Log
	if len(logs) != 80 || !strings.Contains(logs[0], "diagnostic 40") || !strings.Contains(logs[79], "diagnostic 119") {
		t.Fatalf("unexpected ring: %v", logs)
	}
}
