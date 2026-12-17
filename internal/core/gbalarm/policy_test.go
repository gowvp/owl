package gbalarm

import (
	"testing"
	"time"
)

func TestParseNotifyPolicyDefaults(t *testing.T) {
	p := ParseNotifyPolicy("")
	if !p.Enabled || p.DedupeSeconds != 10 || p.RetainDays != 30 {
		t.Fatalf("空策略应回落默认值: %+v", p)
	}
	// 只覆盖部分字段，其余沿用默认
	p2 := ParseNotifyPolicy(`{"enabled":false,"priorities":["1","2"],"dedupe_seconds":5,"muted_types":["5_2"]}`)
	if p2.Enabled || len(p2.Priorities) != 2 || p2.DedupeSeconds != 5 || p2.RetainDays != 30 {
		t.Fatalf("部分字段合并错误: %+v", p2)
	}
	// 非法 JSON 回落默认
	p3 := ParseNotifyPolicy("{bad json")
	if !p3.Enabled || p3.DedupeSeconds != 10 {
		t.Fatalf("非法 JSON 应回落默认: %+v", p3)
	}
}

func TestNotifyPolicyShouldNotify(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)

	// 默认策略：全部通知
	if !DefaultNotifyPolicy().ShouldNotify("4", "5", "2", at) {
		t.Fatal("默认策略应通知运动目标检测")
	}
	// 关闭开关
	p := DefaultNotifyPolicy()
	p.Enabled = false
	if p.ShouldNotify("4", "5", "2", at) {
		t.Fatal("关闭开关后不应通知")
	}
	// 级别过滤
	p = DefaultNotifyPolicy()
	p.Priorities = []string{"1", "2"}
	if p.ShouldNotify("4", "5", "2", at) {
		t.Fatal("四级警情不在允许级别内，不应通知")
	}
	if !p.ShouldNotify("1", "5", "2", at) {
		t.Fatal("一级警情在允许级别内，应通知")
	}
	// 静默类型（方式_类型）
	p = DefaultNotifyPolicy()
	p.MutedTypes = []string{"5_2"}
	if p.ShouldNotify("4", "5", "2", at) {
		t.Fatal("5_2 已静默，不应通知")
	}
	if !p.ShouldNotify("4", "5", "3", at) {
		t.Fatal("未静默的类型仍应通知")
	}
	// 免打扰时段（普通时段）
	p = DefaultNotifyPolicy()
	p.QuietStart, p.QuietEnd = "09:00", "18:00"
	if p.ShouldNotify("4", "5", "2", at) {
		t.Fatal("12:00 位于 09:00-18:00 免打扰内，不应通知")
	}
	// 免打扰跨午夜 22:00-07:00，02:00 应静默、12:00 应通知
	p.QuietStart, p.QuietEnd = "22:00", "07:00"
	at2 := time.Date(2026, 12, 17, 2, 0, 0, 0, time.Local)
	if p.ShouldNotify("4", "5", "2", at2) {
		t.Fatal("02:00 位于跨午夜免打扰内，不应通知")
	}
	if !p.ShouldNotify("4", "5", "2", at) {
		t.Fatal("12:00 不在免打扰内，应通知")
	}
}
