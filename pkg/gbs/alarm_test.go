package gbs

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"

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
