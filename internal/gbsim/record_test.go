package gbsim

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

func TestRecordInfoOverUDP(t *testing.T) {
	platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer platform.Close()
	const channel = "34010000001320000001"
	d, err := start(Config{Server: platform.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"}, []Channel{{channel, "Camera", true}, {"34010000001320000003", "Offline", false}}, &MP4{file: "/private/path/hidden.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	read := func(t *testing.T) (string, *net.UDPAddr) {
		t.Helper()
		_ = platform.SetReadDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 8192)
		n, a, err := platform.ReadFromUDP(b)
		if err != nil {
			t.Fatal(err)
		}
		return string(b[:n]), a
	}
	reg, addr := read(t)
	_, headers, _ := strings.Cut(reg, "\r\n")
	send := func(t *testing.T, msg string) {
		t.Helper()
		if _, err := platform.WriteToUDP([]byte(msg), addr); err != nil {
			t.Fatal(err)
		}
	}
	send(t, "SIP/2.0 200 OK\r\n"+headers)
	for i, tc := range []struct {
		name, id, start, end, typ string
		status, count             int
	}{
		{"time", channel, "2026-01-02T03:04:05", "2026-01-02T04:04:05", "time", 200, 13},
		{"all", channel, "2026-01-02T03:04:05", "2026-01-02T04:04:05", "all", 200, 13},
		{"event", channel, "2026-01-02T03:04:05", "2026-01-02T04:04:05", "event", 200, 0},
		{"offline", "34010000001320000003", "2026-01-02T03:04:05", "2026-01-02T04:04:05", "time", 200, 0},
		{"unknownType", channel, "2026-01-02T03:04:05", "2026-01-02T04:04:05", "unknown", 200, 0},
		{"unknown", "34010000001320000002", "2026-01-02T03:04:05", "2026-01-02T04:04:05", "time", 200, 0},
		{"badDate", channel, "invalid", "2026-01-01T04:04:05", "time", 400, 0},
		{"sameTime", channel, "2026-01-02T03:04:05", "2026-01-02T03:04:05", "time", 400, 0},
		{"noSource", channel, "2026-01-02T03:04:05", "2026-01-02T04:04:05", "time", 200, 0},
		{"invalid", channel, "2026-01-02T03:04:05", "2026-01-01T04:04:05", "time", 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "noSource" {
				d.SetSource(nil)
			}
			sn := i + 100
			body := fmt.Sprintf("<Query><CmdType>RecordInfo</CmdType><SN>%d</SN><DeviceID>%s</DeviceID><StartTime>%s</StartTime><EndTime>%s</EndTime><Type>%s</Type></Query>", sn, tc.id, tc.start, tc.end, tc.typ)
			send(t, fmt.Sprintf("MESSAGE sip:%s@127.0.0.1 SIP/2.0\r\nCall-ID: record%d\r\nCSeq: %d MESSAGE\r\nContent-Length: %d\r\n\r\n%s", tc.id, i, sn, len(body), body))
			ack, _ := read(t)
			if !strings.HasPrefix(ack, fmt.Sprintf("SIP/2.0 %d", tc.status)) {
				t.Fatalf("unexpected response: %s", ack)
			}
			if tc.status != 200 {
				return
			}
			type recordItem struct{ DeviceID, Name, FilePath, StartTime, EndTime, Type string }
			var result struct {
				CmdType, DeviceID string
				SN, SumNum        int
				Items             []recordItem `xml:"RecordList>Item"`
			}
			var items []recordItem
			var xml string
			for {
				msg, _ := read(t)
				_, page, _ := strings.Cut(msg, "\r\n\r\n")
				xml += page
				result.Items = nil
				if err := sip.XMLDecode([]byte(page), &result); err != nil {
					t.Fatal(err)
				}
				if result.CmdType != "RecordInfo" || result.SN != sn || result.DeviceID != tc.id || result.SumNum != tc.count {
					t.Fatalf("unexpected result: %+v", result)
				}
				items = append(items, result.Items...)
				if len(items) >= tc.count {
					break
				}
				if len(result.Items) == 0 {
					t.Fatal("empty page")
				}
			}
			if len(items) != tc.count {
				t.Fatalf("got %d want %d", len(items), tc.count)
			}
			result.Items = items
			for i := 1; i < len(items); i++ {
				if items[i-1].EndTime != items[i].StartTime {
					t.Fatalf("gap or overlap: %+v", items)
				}
			}
			if len(items) > 0 && items[len(items)-1].EndTime != tc.end {
				t.Fatalf("invalid last boundary: %+v", items)
			}

			if tc.count > 0 {
				item := result.Items[0]
				if item.DeviceID != tc.id || item.StartTime != tc.start || item.EndTime != "2026-01-02T03:05:00" || !strings.Contains(item.Name, "模拟") || item.Type != "time" || strings.Contains(xml, "/private/path") {
					t.Fatalf("invalid synthetic record: %+v", item)
				}
			}
		})
	}
}
