package gbs

import (
	"encoding/hex"
	"testing"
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
	pending := &presetPending{device: "device1", channel: "channel1", responses: make(chan presetResponse, 2)}
	presetQueries.Store(123, pending)
	defer presetQueries.Delete(123)
	msg := presetResponse{SN: 123, DeviceID: "channel1", SumNum: 2, Items: []Preset{{ID: "1", Name: "入口"}}}
	if deliverPresetResponse("other", msg) {
		t.Fatal("accepted another device")
	}
	msg.DeviceID = "other"
	if deliverPresetResponse("device1", msg) {
		t.Fatal("accepted another channel")
	}
	if len(pending.responses) != 0 {
		t.Fatal("spoofed response queued")
	}
	msg.DeviceID = "channel1"
	if !deliverPresetResponse("device1", msg) {
		t.Fatal("valid response rejected")
	}
	msg.Items = []Preset{{ID: "2", Name: "出口"}}
	if !deliverPresetResponse("device1", msg) {
		t.Fatal("second packet rejected")
	}
	if (<-pending.responses).Items[0].ID != "1" || (<-pending.responses).Items[0].ID != "2" {
		t.Fatal("lost preset fragments")
	}
}
