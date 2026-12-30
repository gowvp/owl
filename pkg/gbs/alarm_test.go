package gbs

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
)

var errSentinel = errors.New("sentinel")

// TestMessageAlarmResponseParse 验证标准报警事件通知命令的解析
// （GB/T 28181-2022 9.4.3.1 / A.2.5.3 字段：CmdType/SN/DeviceID/AlarmPriority/
// AlarmTime/AlarmMethod/Longitude/Latitude/AlarmType/AlarmTypeParam）。
func TestMessageAlarmResponseParse(t *testing.T) {
	body := []byte(`<?xml version="1.0"?>
<Response>
<CmdType>Alarm</CmdType>
<SN>940320</SN>
<DeviceID>32010200001200000001</DeviceID>
<AlarmPriority>2</AlarmPriority>
<AlarmTime>2026-12-15T16:30:00</AlarmTime>
<AlarmMethod>2</AlarmMethod>
<AlarmType>1</AlarmType>
<Longitude>118.78</Longitude>
<Latitude>32.04</Latitude>
</Response>`)
	var msg MessageAlarmResponse
	if err := xml.Unmarshal(body, &msg); err != nil {
		t.Fatalf("xml.Unmarshal: %v", err)
	}
	if msg.CmdType != "Alarm" {
		t.Errorf("CmdType = %q, want Alarm", msg.CmdType)
	}
	if msg.SN != 940320 {
		t.Errorf("SN = %d, want 940320", msg.SN)
	}
	if msg.DeviceID != "32010200001200000001" {
		t.Errorf("DeviceID = %q", msg.DeviceID)
	}
	if msg.AlarmPriority != "2" || msg.AlarmMethod != "2" || msg.AlarmType != "1" {
		t.Errorf("priority/method/type = %s/%s/%s, want 2/2/1", msg.AlarmPriority, msg.AlarmMethod, msg.AlarmType)
	}
	if msg.AlarmTime != "2026-12-15T16:30:00" {
		t.Errorf("AlarmTime = %q", msg.AlarmTime)
	}
	if msg.Longitude != "118.78" || msg.Latitude != "32.04" {
		t.Errorf("lon/lat = %s/%s", msg.Longitude, msg.Latitude)
	}
}

// TestGetAlarmResponseXML 验证报警通知应答命令格式（GB/T 28181-2022 A.2.6.3：
// CmdType 固定 Alarm、SN/DeviceID 回显、Result 取值 OK/ERROR）。
func TestGetAlarmResponseXML(t *testing.T) {
	out := string(sip.GetAlarmResponseXML(940320, "32010200001200000001", "OK"))
	for _, want := range []string{
		"<CmdType>Alarm</CmdType>",
		"<SN>940320</SN>",
		"<DeviceID>32010200001200000001</DeviceID>",
		"<Result>OK</Result>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("应答 XML 缺少 %s，实际：\n%s", want, out)
		}
	}
	errOut := string(sip.GetAlarmResponseXML(1, "dev", "ERROR"))
	if !strings.Contains(errOut, "<Result>ERROR</Result>") {
		t.Errorf("ERROR 应答格式错误：\n%s", errOut)
	}
}

// TestDispatchAlarm 验证分发函数注册与调用（wsnotify 同模式：atomic.Value + 类型断言）。
func TestDispatchAlarm(t *testing.T) {
	var got *AlarmEvent
	SetAlarmFunc(func(ev *AlarmEvent) error {
		got = ev
		return errSentinel
	})
	err := dispatchAlarm(&AlarmEvent{DeviceID: "32010200001200000001", AlarmMethod: "2"})
	if got == nil || got.DeviceID != "32010200001200000001" {
		t.Fatalf("分发函数未被调用或参数丢失: %+v", got)
	}
	if err != errSentinel {
		t.Errorf("分发函数错误未透传: %v", err)
	}
}

// alarmSourceStorer 内存设备存储：仅一台在线设备，带一个 NVR 子通道（用于报警源回溯测试）。
type alarmSourceStorer struct {
	fakeMemoryStorer
	dev *Device
}

func (s alarmSourceStorer) Load(deviceID string) (*Device, bool) {
	if s.dev != nil && deviceID == "32010200001180000001" {
		return s.dev, true
	}
	return nil, false
}

func (s alarmSourceStorer) RangeDevices(fn func(key string, value *Device) bool) {
	if s.dev != nil {
		fn("32010200001180000001", s.dev)
	}
}

// TestAlarmTargetFallbackToChannel 报警事件 DeviceID 为 NVR 子通道编码时，
// 内存路由表只有设备编码，需按通道归属回溯到通道目标再回送报警应答（9.4.3.2）。
func TestAlarmTargetFallbackToChannel(t *testing.T) {
	dev := &Device{IsOnline: true, Address: "127.0.0.1:5060"}
	dev.LoadChannels(&ipc.Channel{ChannelID: "34020000001320000005"})
	api := &GB28181API{svr: &Server{memoryStorer: alarmSourceStorer{dev: dev}}}

	// 设备编码直接命中设备
	if target, ok := api.alarmTarget("32010200001180000001"); !ok || target != dev {
		t.Fatalf("设备编码应直接命中设备，实际 ok=%v target=%+v", ok, target)
	}
	// 通道编码回溯到通道目标（To URI 为通道编码）
	target, ok := api.alarmTarget("34020000001320000005")
	if !ok {
		t.Fatal("通道编码应回溯到所属设备的通道目标")
	}
	if ch, ok := target.(*Channel); !ok || ch.ChannelID != "34020000001320000005" {
		t.Fatalf("应返回通道目标，实际 %T %+v", target, target)
	}
	// 未知编码不命中，不阻断 SIP 200 OK
	if target, ok := api.alarmTarget("34020000001320000005x"); ok {
		t.Fatalf("未知编码不应命中，实际 %+v", target)
	}
}
