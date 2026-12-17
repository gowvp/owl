package gbs

import (
	"encoding/xml"
	"testing"
)

// TestMessageAlarmInfoParse 回归：设备（TPSEE）把 AlarmType/AlarmTypeParam 放在
// <Info> 子节点里（GB/T 28181 A.2.5.3 的写法），此前只收顶层字段导致类型为空。
func TestMessageAlarmInfoParse(t *testing.T) {
	body := []byte(`<?xml version="1.0"?>
<Notify>
<CmdType>Alarm</CmdType>
<SN>16</SN>
<DeviceID>34020000001320000005</DeviceID>
<AlarmPriority>4</AlarmPriority>
<AlarmTime>2026-12-17T15:09:48</AlarmTime>
<AlarmMethod>5</AlarmMethod>
<AlarmDescription>Local Channel05 Motion</AlarmDescription>
<Info>
	<AlarmType>2</AlarmType>
	<AlarmTypeParam>Motion</AlarmTypeParam>
</Info>
</Notify>`)
	var msg MessageAlarmResponse
	if err := xml.Unmarshal(body, &msg); err != nil {
		t.Fatalf("xml.Unmarshal: %v", err)
	}
	typ, param := msg.firstAlarmInfo()
	if typ != "2" || param != "Motion" {
		t.Fatalf("Info 解析失败: type=%q param=%q", typ, param)
	}
	if msg.AlarmDescription != "Local Channel05 Motion" {
		t.Errorf("AlarmDescription = %q", msg.AlarmDescription)
	}
	if msg.AlarmPriority != "4" || msg.AlarmMethod != "5" {
		t.Errorf("priority/method = %s/%s", msg.AlarmPriority, msg.AlarmMethod)
	}
	// 顶层 AlarmType 兼容（老设备/Linux 风格）
	top := &MessageAlarmResponse{AlarmType: "7"}
	if got, _ := top.firstAlarmInfo(); got != "" {
		t.Errorf("无 Info 时 firstAlarmInfo 应返回空，实际 %q", got)
	}
}
