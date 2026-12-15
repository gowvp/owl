package ipc

import "testing"

// TestDeviceExtRecordModeSemantics record_mode 空值语义回归测试：
// 空串 = none（不录制），与全局录制开关的「默认关闭」语义一致。
// 防止回退到「空串 = always」（设备删除重加后新通道默认持续录制，
// 显示与事实不符且占用 NVR 并发名额）。
func TestDeviceExtRecordModeSemantics(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		getWant  string
		always   bool
		ai       bool
		noneWant bool
	}{
		{"empty=none", "", "none", false, false, true},
		{"always", "always", "always", true, false, false},
		{"ai", "ai", "ai", false, true, false},
		{"none", "none", "none", false, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := &DeviceExt{RecordMode: c.mode}
			if got := e.GetRecordMode(); got != c.getWant {
				t.Errorf("GetRecordMode(%q) = %q, want %q", c.mode, got, c.getWant)
			}
			if e.IsAlwaysRecord() != c.always {
				t.Errorf("IsAlwaysRecord(%q) = %v, want %v", c.mode, e.IsAlwaysRecord(), c.always)
			}
			if e.IsAIRecord() != c.ai {
				t.Errorf("IsAIRecord(%q) = %v, want %v", c.mode, e.IsAIRecord(), c.ai)
			}
			if e.IsNoneRecord() != c.noneWant {
				t.Errorf("IsNoneRecord(%q) = %v, want %v", c.mode, e.IsNoneRecord(), c.noneWant)
			}
		})
	}
}
