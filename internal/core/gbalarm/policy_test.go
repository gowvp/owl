package gbalarm

import (
	"testing"
	"time"
)

func TestParseNotifyPolicyDefaults(t *testing.T) {
	// 默认不自动清理：retention_enabled=false，老实例升级不会删除历史告警
	p := ParseNotifyPolicy("")
	if !p.Enabled || p.DedupeSeconds != 10 || p.RetentionEnabled || p.RetainDays != 30 {
		t.Fatalf("空策略应回落默认值(清理关闭): %+v", p)
	}
	if DefaultNotifyPolicy().RetentionEnabled {
		t.Fatal("DefaultNotifyPolicy 默认必须关闭自动清理")
	}
	if _, enabled := DefaultNotifyPolicy().ShouldCleanup(); enabled {
		t.Fatal("默认策略不应启用清理")
	}
	// 只覆盖部分字段，其余沿用默认（清理仍为关闭）
	p2 := ParseNotifyPolicy(`{"enabled":false,"priorities":["1","2"],"dedupe_seconds":5,"muted_types":["5_2"]}`)
	if p2.Enabled || len(p2.Priorities) != 2 || p2.DedupeSeconds != 5 || p2.RetentionEnabled {
		t.Fatalf("部分字段合并错误: %+v", p2)
	}
	// 只写 retain_days（旧前端/手工写入）不得隐式开启清理
	pOld := ParseNotifyPolicy(`{"retain_days":7}`)
	if pOld.RetainDays != 7 || pOld.RetentionEnabled {
		t.Fatalf("retain_days 单独出现不应启用清理: %+v", pOld)
	}
	if _, enabled := pOld.ShouldCleanup(); enabled {
		t.Fatal("旧配置只有 retain_days 时不得启用清理")
	}
	// 管理员显式开启
	p4 := ParseNotifyPolicy(`{"retention_enabled":true,"retain_days":30}`)
	if !p4.RetentionEnabled || p4.RetainDays != 30 {
		t.Fatalf("显式开启清理应生效: %+v", p4)
	}
	if d, enabled := p4.ShouldCleanup(); !enabled || d != 30 {
		t.Fatalf("启用后清理天数应为 30，实际 %d/%v", d, enabled)
	}
	// 开启但天数 <=0 不清理
	p5 := ParseNotifyPolicy(`{"retention_enabled":true,"retain_days":0}`)
	if _, enabled := p5.ShouldCleanup(); enabled {
		t.Fatal("retain_days<=0 时不应清理")
	}
	// 非法 JSON 回落默认
	p3 := ParseNotifyPolicy("{bad json")
	if !p3.Enabled || p3.DedupeSeconds != 10 || p3.RetentionEnabled {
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
