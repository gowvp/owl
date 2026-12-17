package gbs

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

func TestExtendedPTZWireCommands(t *testing.T) {
	cases := []struct {
		in     ExtendedPTZ
		prefix string
	}{
		{ExtendedPTZ{Action: "preset", Operation: "set", ID: 1}, "A50F0181010100"},
		{ExtendedPTZ{Action: "preset", Operation: "goto", ID: 255}, "A50F018201FF00"},
		{ExtendedPTZ{Action: "preset", Operation: "remove", ID: 7}, "A50F0183010700"},
		{ExtendedPTZ{Action: "focus", Operation: "near", Value: 100}, "A50F0142640000"},
		{ExtendedPTZ{Action: "focus", Operation: "far", Value: 255}, "A50F0141FF0000"},
		{ExtendedPTZ{Action: "iris", Operation: "in", Value: 100}, "A50F0144006400"},
		{ExtendedPTZ{Action: "iris", Operation: "out", Value: 255}, "A50F014800FF00"},
		{ExtendedPTZ{Action: "focus", Operation: "stop"}, "A50F0140000000"},
		{ExtendedPTZ{Action: "cruise", Operation: "add", ID: 1, Point: 2}, "A50F0184010200"},
		{ExtendedPTZ{Action: "cruise", Operation: "remove", ID: 1, Point: 2}, "A50F0185010200"},
		{ExtendedPTZ{Action: "cruise", Operation: "speed", ID: 1, Value: 4095}, "A50F018601FFF0"},
		{ExtendedPTZ{Action: "cruise", Operation: "time", ID: 1, Value: 256}, "A50F0187010010"},
		{ExtendedPTZ{Action: "cruise", Operation: "start", ID: 1}, "A50F0188010000"},
		{ExtendedPTZ{Action: "scan", Operation: "start", ID: 1}, "A50F0189010000"},
		{ExtendedPTZ{Action: "scan", Operation: "left", ID: 1}, "A50F0189010100"},
		{ExtendedPTZ{Action: "scan", Operation: "right", ID: 1}, "A50F0189010200"},
		{ExtendedPTZ{Action: "scan", Operation: "speed", ID: 1, Value: 4095}, "A50F018A01FFF0"},
		{ExtendedPTZ{Action: "scan", Operation: "stop", ID: 1}, "A50F0100000000"},
		{ExtendedPTZ{Action: "continuous", Direction: "up", Speed: 1}, "A50F0108FFFF00"},
		{ExtendedPTZ{Action: "continuous", Direction: "zoomin", Speed: 1}, "A50F01100000F0"},
	}
	for _, tc := range cases {
		cmd, err := BuildExtendedPTZ(tc.in)
		if err != nil || len(cmd) != 16 || cmd[:14] != tc.prefix {
			t.Errorf("%+v: %s %v", tc.in, cmd, err)
			continue
		}
		data, _ := hex.DecodeString(cmd)
		var sum byte
		for _, b := range data[:7] {
			sum += b
		}
		if sum != data[7] {
			t.Errorf("invalid checksum %s", cmd)
		}
	}
	for _, in := range []ExtendedPTZ{
		{Action: "cruise", Operation: "remove", ID: 2}, {Action: "cruise", Operation: "remove", Point: 7},
		{Action: "preset", Operation: "set", ID: 0}, {Action: "preset", Operation: "goto", ID: 256},
		{Action: "focus", Operation: "unknown"}, {Action: "iris", Operation: "in", Value: 256},
		{Action: "cruise", Operation: "speed", Value: 4096}, {Action: "scan", Operation: "speed", Value: 0},
		{Action: "cruise", Operation: "add", ID: 1, Point: 0}, {Action: "continuous", Direction: "up", Speed: 2},
	} {
		if cmd, err := BuildExtendedPTZ(in); err == nil {
			t.Errorf("accepted %+v -> %s", in, cmd)
		}
	}
}

func TestPresetResponseCorrelation(t *testing.T) {
	var s Server
	pending := &presetPending{device: "device1", channel: "channel1", responses: make(chan presetResponse, 3)}
	s.presetQueries.Store(123, pending)
	for i, item := range []string{"007", "7", "2"} {
		xml := "<?xml version=\"1.0\" encoding=\"GB2312\"?><Response><CmdType>PresetQuery</CmdType><SN>123</SN><DeviceID>channel1</DeviceID><SumNum>2</SumNum><PresetList Num=\"1\"><Item><PresetID>" + item + "</PresetID><PresetName> 入口 </PresetName></Item></PresetList></Response>"
		var msg presetResponse
		if err := sip.XMLDecode([]byte(xml), &msg); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if s.deliverPresetResponse("other", msg) {
				t.Fatal("wrong device")
			}
			msg.DeviceID = "other"
			if s.deliverPresetResponse("device1", msg) {
				t.Fatal("wrong channel")
			}
			msg.DeviceID = "channel1"
		}
		if !s.deliverPresetResponse("device1", msg) {
			t.Fatal("valid response rejected")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	items, err := pending.wait(ctx, nil)
	if err != nil || len(items) != 2 || items[0].ID != "2" || items[1].ID != "7" || items[1].Name != "入口" {
		t.Fatalf("%+v %v", items, err)
	}
}

func TestPresetQueryWire(t *testing.T) {
	body, err := presetQueryXML(456, "channel1")
	if err != nil || string(body) != "<?xml version=\"1.0\" encoding=\"GB2312\"?>\r\n<Query><CmdType>PresetQuery</CmdType><SN>456</SN><DeviceID>channel1</DeviceID></Query>" {
		t.Fatalf("%s %v", body, err)
	}
	var msg presetResponse
	if err := sip.XMLDecode([]byte(`<Response><PresetList Num="2"><Item><PresetID>1</PresetID></Item></PresetList></Response>`), &msg); err != nil {
		t.Fatal(err)
	}
	if n, err := msg.count(); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	pending := presetPending{responses: make(chan presetResponse, 1)}
	acks := make(chan *sip.Response, 2)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	acks <- sip.NewResponse("", sip.DefaultSipVersion, 200, "OK", nil, nil)
	acks <- sip.NewResponse("", sip.DefaultSipVersion, 403, "Forbidden", nil, nil)
	if _, err := pending.wait(ctx, acks); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatal(err)
	}
	var empty presetResponse
	if err := sip.XMLDecode([]byte(`<Response><SumNum>0</SumNum></Response>`), &empty); err != nil {
		t.Fatal(err)
	}
	pending.responses <- empty
	if items, err := pending.wait(ctx, nil); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}
