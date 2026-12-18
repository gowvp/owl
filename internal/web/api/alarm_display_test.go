package api

import "testing"

// 报警推送文案里的类型/方式中文名映射（设备上报 <Info><AlarmType>2</AlarmType> + 方式 5 → 运动目标检测）
func TestAlarmDisplayName(t *testing.T) {
	cases := []struct {
		method, typ, param, desc, want string
	}{
		{"5", "2", "Motion", "Local Channel05 Motion", "视频报警/运动目标检测(Motion)"},
		{"5", "2", "", "Local Channel05 Motion", "视频报警/运动目标检测(Local Channel05 Motion)"},
		{"2", "1", "", "", "设备报警/视频丢失"},
		{"5", "99", "", "", "视频报警/99"},
		{"5", "", "", "", "视频报警"},
		{"9", "1", "", "", "9/1"},
	}
	for _, c := range cases {
		if got := alarmDisplayName(c.method, c.typ, c.param, c.desc); got != c.want {
			t.Errorf("alarmDisplayName(%q,%q,%q,%q) = %q, want %q", c.method, c.typ, c.param, c.desc, got, c.want)
		}
	}
	// 未知报警类型回退原始编码；空类型返回空
	if got := alarmTypeDisplay("5", "77"); got != "77" {
		t.Errorf("未知类型应回退编码，实际 %q", got)
	}
	if got := alarmTypeDisplay("5", ""); got != "" {
		t.Errorf("空类型应返回空，实际 %q", got)
	}
}
