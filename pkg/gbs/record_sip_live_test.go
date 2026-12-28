package gbs

import (
	"context"
	"fmt"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"net"
	"strings"
	"testing"
	"time"
)

type actualRecordQuery struct {
	SN        int
	DeviceID  string
	StartTime string
	EndTime   string
}

func TestRecordActualSIPUDPPartialAndNoReply(t *testing.T) {
	for _, mode := range []string{"partial", "none", "duplicate-complete"} {
		t.Run(mode, func(t *testing.T) {
			// Real SIP UDP send/ACK, isolated sockets. No live devices or external network.
			listen := func() *net.UDPConn {
				c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { c.Close() })
				return c
			}
			local, peer := listen(), listen()
			conn := sip.NewUDPConnection(local)
			cfg := &conf.Bootstrap{Sip: conf.SIP{Host: "127.0.0.1", Port: local.LocalAddr().(*net.UDPAddr).Port, ID: "34020000002000000001"}}
			api := &GB28181API{cfg: cfg}
			transport := sip.NewServer(sipFrom(api.sipConfig()))
			defer transport.Close()
			deviceID, target := "34020000001320000001", "34020000001320000002"
			address := sipFrom(conf.SIP{Host: "127.0.0.1", Port: peer.LocalAddr().(*net.UDPAddr).Port, ID: deviceID})
			dev := &Device{IsOnline: true, conn: conn, source: peer.LocalAddr(), to: address}
			api.svr = &Server{Server: transport, gb: api, memoryStorer: onlineMemoryStorer{dev: dev}}
			start := time.Date(2024, 3, 3, 0, 0, 0, 0, time.Local)
			ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
			defer cancel()
			type result struct {
				r   *Records
				err error
			}
			done := make(chan result, 1)
			go func() {
				r, e := api.QueryRecordInfo(ctx, "platform-"+mode, deviceID, target, start.Unix(), start.AddDate(0, 0, 3).Unix(), "all", "q-"+mode)
				done <- result{r, e}
			}()
			peer.SetReadDeadline(time.Now().Add(time.Second))
			buf := make([]byte, 65535)
			n, _, err := peer.ReadFromUDP(buf)
			if err != nil {
				t.Fatal(err)
			}
			_, raw, ok := strings.Cut(string(buf[:n]), "\r\n\r\n")
			if !ok {
				t.Fatal("no actual SIP body")
			}
			var q actualRecordQuery
			if err = sip.XMLDecode([]byte(raw), &q); err != nil {
				t.Fatal(err)
			}
			if q.DeviceID != target || q.SN == 0 || q.StartTime != "2024-03-03T00:00:00" || q.EndTime != "2024-03-06T00:00:00" {
				t.Fatalf("actual query mismatch %+v", q)
			}
			send := func(name string, s, e string) {
				text := fmt.Sprintf("<Response><CmdType>RecordInfo</CmdType><SN>%d</SN><DeviceID>%s</DeviceID><SumNum>2</SumNum><RecordList Num=\"1\"><Item><DeviceID>%s</DeviceID><StartTime>%s</StartTime><EndTime>%s</EndTime><FilePath>%s</FilePath><Type>time</Type></Item></RecordList></Response>", q.SN, target, target, s, e, name)
				to := sipFrom(api.sipConfig())
				headers := sip.NewHeaderBuilder().SetFrom(address).SetTo(to).SetMethod(sip.MethodMessage).SetContentType(&sip.ContentTypeXML).AddVia(&sip.ViaHop{ProtocolName: "SIP", ProtocolVersion: "2.0", Transport: "UDP", Host: "127.0.0.1", Port: sip.NewPort(peer.LocalAddr().(*net.UDPAddr).Port), Params: sip.NewParams()}).Build()
				req := sip.NewRequest("", sip.MethodMessage, to.URI, sip.DefaultSipVersion, headers, []byte(text))
				if h, ok := req.To(); ok {
					h.Params = sip.NewParams()
				}

				req.SetSource(peer.LocalAddr())
				req.SetDestination(local.LocalAddr())
				req.SetConnection(conn)
				tx := sip.NewTransaction("test-"+name, conn)
				defer tx.Close()
				api.sipMessageRecordInfo(&sip.Context{Request: req, Tx: tx, DeviceID: deviceID, Source: peer.LocalAddr()})
				peer.SetReadDeadline(time.Now().Add(time.Second))
				n, _, err = peer.ReadFromUDP(buf)
				if err != nil || !strings.HasPrefix(string(buf[:n]), "SIP/2.0 200") {
					t.Fatalf("actual SIP acknowledgement %v %q", err, buf[:n])
				}
			}
			if mode != "none" {
				send("one", "2024-03-03T01:00:00", "2024-03-03T02:00:00")
			}
			if mode == "duplicate-complete" {
				send("one", "2024-03-03T01:00:00", "2024-03-03T02:00:00")
				send("two", "2024-03-05T01:00:00", "2024-03-06T01:00:00")
			}
			select {
			case got := <-done:
				want := 0
				if mode == "partial" {
					want = 1
				}
				if mode == "duplicate-complete" {
					want = 2
				}
				if got.err != nil || got.r == nil || got.r.Received != want || got.r.Partial != (want < 2) || got.r.Data == nil {
					t.Fatalf("actual SIP query result %+v error:%v", got.r, got.err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("query hung")
			}
		})
	}
}
