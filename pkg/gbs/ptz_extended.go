package gbs

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

// ExtendedPTZ describes GB28181 front-end commands. Wire semantics were
// cross-checked against WVP's public PtzController and SIPCommander.
type ExtendedPTZ struct {
	Action    string  `json:"action"`
	Operation string  `json:"operation"`
	ID        int     `json:"id"`
	Point     int     `json:"point"`
	Value     int     `json:"value"`
	Direction string  `json:"direction"`
	Speed     float64 `json:"speed"`
}

func FrontEndCommand(code, p1, p2, high int) string {
	data := []byte{0xa5, 0x0f, 1, byte(code), byte(p1), byte(p2), byte(high << 4), 0}
	for _, b := range data[:7] {
		data[7] += b
	}
	return strings.ToUpper(hex.EncodeToString(data))
}

func BuildExtendedPTZ(in ExtendedPTZ) (string, error) {
	bad := func() (string, error) { return "", fmt.Errorf("无效云台参数: %s/%s", in.Action, in.Operation) }
	switch in.Action {
	case "continuous":
		if in.Speed < 0 || in.Speed > 1 {
			return bad()
		}
		code := map[string]int{"right": 1, "left": 2, "down": 4, "up": 8, "upleft": 10, "upright": 9, "downleft": 6, "downright": 5, "zoomin": 16, "zoomout": 32}[in.Direction]
		if code == 0 {
			return bad()
		}
		speed := int(in.Speed * 255)
		if speed == 0 {
			speed = 1
		}
		if code >= 16 {
			return FrontEndCommand(code, 0, 0, max(1, speed>>4)), nil
		}
		return FrontEndCommand(code, speed, speed, 0), nil
	case "stop":
		return FrontEndCommand(0, 0, 0, 0), nil
	case "focus", "iris":
		if in.Value < 0 || in.Value > 255 {
			return bad()
		}
		code, p1, p2 := 0x40, 0, 0
		if in.Action == "focus" {
			switch in.Operation {
			case "near":
				code = 0x42
			case "far":
				code = 0x41
			case "stop":
			default:
				return bad()
			}
			if in.Operation != "stop" {
				p1 = in.Value
			}
		} else {
			switch in.Operation {
			case "in":
				code = 0x44
			case "out":
				code = 0x48
			case "stop":
			default:
				return bad()
			}
			if in.Operation != "stop" {
				p2 = in.Value
			}
		}
		return FrontEndCommand(code, p1, p2, 0), nil
	case "preset":
		if in.ID < 1 || in.ID > 255 {
			return bad()
		}
		code := map[string]int{"set": 0x81, "goto": 0x82, "remove": 0x83}[in.Operation]
		if code == 0 {
			return bad()
		}
		return FrontEndCommand(code, 1, in.ID, 0), nil
	case "cruise", "scan":
		if in.ID < 0 || in.ID > 255 {
			return bad()
		}
		if in.Operation == "stop" {
			return FrontEndCommand(0, 0, 0, 0), nil
		}
		if in.Action == "cruise" {
			switch in.Operation {
			case "add", "remove":
				if in.Point < 0 || in.Point > 255 || (in.Operation == "add" && (in.ID == 0 || in.Point == 0)) {
					return bad()
				}
				code := 0x84
				if in.Operation == "remove" {
					code = 0x85
				}
				return FrontEndCommand(code, in.ID, in.Point, 0), nil
			case "speed", "time":
				if in.Value < 1 || in.Value > 4095 {
					return bad()
				}
				code := 0x86
				if in.Operation == "time" {
					code = 0x87
				}
				return FrontEndCommand(code, in.ID, in.Value&255, in.Value>>8), nil
			case "start":
				return FrontEndCommand(0x88, in.ID, 0, 0), nil
			}
		} else {
			switch in.Operation {
			case "start":
				return FrontEndCommand(0x89, in.ID, 0, 0), nil
			case "left":
				return FrontEndCommand(0x89, in.ID, 1, 0), nil
			case "right":
				return FrontEndCommand(0x89, in.ID, 2, 0), nil
			case "speed":
				if in.Value < 1 || in.Value > 4095 {
					return bad()
				}
				return FrontEndCommand(0x8a, in.ID, in.Value&255, in.Value>>8), nil
			}
		}
	}
	return bad()
}

type Preset struct {
	ID   string `xml:"PresetID" json:"id"`
	Name string `xml:"PresetName" json:"name"`
}
type presetResponse struct {
	SN       int      `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
	SumNum   int      `xml:"SumNum"`
	Result   string   `xml:"Result"`
	Items    []Preset `xml:"PresetList>Item"`
}
type presetPending struct {
	device, channel string
	responses       chan presetResponse
}

var presetQueries sync.Map

func (s *Server) QueryPresets(ctx context.Context, deviceID, channelID string) ([]Preset, error) {
	dev, ok := s.memoryStorer.Load(deviceID)
	if !ok || !dev.IsOnline {
		return nil, fmt.Errorf("设备离线")
	}
	if _, ok = dev.GetChannel(channelID); !ok {
		return nil, fmt.Errorf("通道不存在")
	}
	sn := getNextPTZSN()
	pending := &presetPending{device: deviceID, channel: channelID, responses: make(chan presetResponse, 32)}
	presetQueries.Store(sn, pending)
	defer presetQueries.Delete(sn)
	body, err := xml.Marshal(struct {
		XMLName  xml.Name `xml:"Query"`
		CmdType  string   `xml:"CmdType"`
		SN       int      `xml:"SN"`
		DeviceID string   `xml:"DeviceID"`
	}{CmdType: "PresetQuery", SN: sn, DeviceID: channelID})
	if err != nil {
		return nil, err
	}
	// The response is a separate SIP MESSAGE, not the MESSAGE transaction's 200.
	_, err = s.wrapRequest(dev, sip.MethodMessage, &sip.ContentTypeXML, body)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	items := []Preset{}
	seen := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("预置位查询未完成: %w", ctx.Err())
		case msg := <-pending.responses:
			if msg.Result != "" && !strings.EqualFold(msg.Result, "OK") {
				return nil, fmt.Errorf("设备拒绝预置位查询: %s", msg.Result)
			}
			for _, item := range msg.Items {
				if !seen[item.ID] {
					seen[item.ID] = true
					items = append(items, item)
				}
			}
			if len(items) >= msg.SumNum {
				return items, nil
			}
		}
	}
}

func (g *GB28181API) handlePresetQuery(ctx *sip.Context) {
	var msg presetResponse
	if err := sip.XMLDecode(ctx.Request.Body(), &msg); err != nil || msg.SumNum < 0 || msg.SumNum > 4096 {
		ctx.String(400, "invalid preset response")
		return
	}
	if !deliverPresetResponse(ctx.DeviceID, msg) {
		ctx.String(403, "device mismatch")
		return
	}
	ctx.String(200, "OK")
}

// Correlate source device, target channel and SN before exposing a response.
func deliverPresetResponse(device string, msg presetResponse) bool {
	value, ok := presetQueries.Load(msg.SN)
	if !ok {
		return true
	}
	pending := value.(*presetPending)
	if device != pending.device || msg.DeviceID != pending.channel {
		return false
	}
	select {
	case pending.responses <- msg:
	default:
	}
	return true
}
