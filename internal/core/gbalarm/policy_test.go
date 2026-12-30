package gbalarm

import (
	"testing"
	"time"
)

func TestParseNotifyPolicyDefaults(t *testing.T) {
	p := ParseNotifyPolicy("")
	if !p.Enabled || p.DedupeSeconds != 10 {
		t.Fatalf("空策略应回落默认值: %+v", p)
	}
	if len(p.Site.Priorities) != 5 || len(p.Webhook.Priorities) != 5 {
		t.Fatalf("默认站内/webhook 都应允许全部级别(含未分级): %+v", p)
	}
	// 旧版扁平字段兼容：顶层 priorities/muted_types 按站内规则读取，其余默认保留
	p2 := ParseNotifyPolicy(`{"enabled":false,"priorities":["1","2"],"dedupe_seconds":5,"muted_types":["5_2"]}`)
	if p2.Enabled || len(p2.Site.Priorities) != 2 || p2.DedupeSeconds != 5 {
		t.Fatalf("部分字段合并错误: %+v", p2)
	}
	if len(p2.Webhook.Priorities) != 5 {
		t.Fatalf("旧配置未指定 webhook 时应保留默认全部级别: %+v", p2.Webhook)
	}
	// 新版按通道分级：只覆盖出现的字段，其余沿用默认
	pNew := ParseNotifyPolicy(`{"site":{"priorities":["1"]},"webhook":{"priorities":["3","4","unknown"]}}`)
	if len(pNew.Site.Priorities) != 1 || pNew.Site.Priorities[0] != "1" {
		t.Fatalf("站内级别解析错误: %+v", pNew.Site)
	}
	if len(pNew.Webhook.Priorities) != 3 || pNew.Webhook.Priorities[2] != "unknown" {
		t.Fatalf("webhook 级别解析错误: %+v", pNew.Webhook)
	}
	if !pNew.Enabled || pNew.DedupeSeconds != 10 {
		t.Fatalf("未出现的字段应保留默认值: %+v", pNew)
	}
	// 非法 JSON 回落默认
	p3 := ParseNotifyPolicy("{bad json")
	if !p3.Enabled || p3.DedupeSeconds != 10 {
		t.Fatalf("非法 JSON 应回落默认: %+v", p3)
	}
}

// TestPriorityBucket 报警级别归并：合法 1~4 原样，其余归入 unknown
func TestPriorityBucket(t *testing.T) {
	for in, want := range map[string]string{"1": "1", "2": "2", "3": "3", "4": "4", "": "unknown", "9": "unknown", " 4 ": "4", "x": "unknown"} {
		if got := PriorityBucket(in); got != want {
			t.Errorf("PriorityBucket(%q)=%q, want %q", in, got, want)
		}
	}
}

// TestNotifyPolicyChannels 站内弹窗与 webhook 各自按级别规则过滤，互不影响
func TestNotifyPolicyChannels(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)

	// 默认策略：全部通知
	if !DefaultNotifyPolicy().ShouldNotifySite("4", "5", "2", at) {
		t.Fatal("默认策略站内应通知运动目标检测")
	}
	if !DefaultNotifyPolicy().ShouldNotifyWebhook("4", "5", "2", at) {
		t.Fatal("默认策略 webhook 应通知运动目标检测")
	}
	// 关闭开关：两通道都不通知
	p := DefaultNotifyPolicy()
	p.Enabled = false
	if p.ShouldNotifySite("4", "5", "2", at) || p.ShouldNotifyWebhook("4", "5", "2", at) {
		t.Fatal("关闭通知总开关后两通道都不应通知")
	}
	// 站内只允许 1~2 级，webhook 允许 3~4 级：互不干扰
	p = DefaultNotifyPolicy()
	p.Site.Priorities = []string{"1", "2"}
	p.Webhook.Priorities = []string{"3", "4"}
	if p.ShouldNotifySite("4", "5", "2", at) {
		t.Fatal("四级不在站内允许级别内，站内不应通知")
	}
	if !p.ShouldNotifyWebhook("4", "5", "2", at) {
		t.Fatal("四级在 webhook 允许级别内，webhook 应通知")
	}
	if !p.ShouldNotifySite("1", "5", "2", at) {
		t.Fatal("一级在站内允许级别内，站内应通知")
	}
	if p.ShouldNotifyWebhook("1", "5", "2", at) {
		t.Fatal("一级不在 webhook 允许级别内，webhook 不应通知")
	}
	// 空级别（未分级）按 unknown 处理：只有允许 unknown 时才通知
	p = DefaultNotifyPolicy()
	p.Site.Priorities = []string{"1", "2"}
	if p.ShouldNotifySite("", "5", "2", at) {
		t.Fatal("未分级不在允许列表内，站内不应通知")
	}
	p.Site.Priorities = []string{"unknown"}
	if !p.ShouldNotifySite("", "5", "2", at) {
		t.Fatal("允许 unknown 时未分级应通知")
	}
	// 允许列表为空=该通道不通知任何级别
	p.Site.Priorities = nil
	if p.ShouldNotifySite("1", "5", "2", at) || p.ShouldNotifySite("4", "5", "2", at) {
		t.Fatal("允许级别为空时不应通知任何级别")
	}
	// 静默类型（方式_类型）：两通道都静默
	p = DefaultNotifyPolicy()
	p.MutedTypes = []string{"5_2"}
	if p.ShouldNotifySite("4", "5", "2", at) || p.ShouldNotifyWebhook("4", "5", "2", at) {
		t.Fatal("5_2 已静默，两通道都不应通知")
	}
	if !p.ShouldNotifySite("4", "5", "3", at) {
		t.Fatal("未静默的类型仍应通知")
	}
	// 免打扰时段（普通时段）两通道都静默
	p = DefaultNotifyPolicy()
	p.QuietStart, p.QuietEnd = "09:00", "18:00"
	if p.ShouldNotifySite("4", "5", "2", at) || p.ShouldNotifyWebhook("4", "5", "2", at) {
		t.Fatal("12:00 位于 09:00-18:00 免打扰内，两通道都不应通知")
	}
	// 免打扰跨午夜 22:00-07:00，02:00 应静默、12:00 应通知
	p.QuietStart, p.QuietEnd = "22:00", "07:00"
	at2 := time.Date(2026, 12, 17, 2, 0, 0, 0, time.Local)
	if p.ShouldNotifySite("4", "5", "2", at2) {
		t.Fatal("02:00 位于跨午夜免打扰内，不应通知")
	}
	if !p.ShouldNotifySite("4", "5", "2", at) {
		t.Fatal("12:00 不在免打扰内，应通知")
	}
}

// TestRetentionPolicy 清理策略解析（含旧版字段兼容）、默认关闭与截止时间计算
func TestRetentionPolicy(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	// 默认关闭清理：未配置/升级实例不得自动删除历史告警
	p := DefaultNotifyPolicy()
	if p.RetentionMode != RetentionModeOff || p.RetentionDays != DefaultRetentionDays || p.RetentionBefore != "" {
		t.Fatalf("默认清理策略应为关闭: %+v", p)
	}
	if _, ok := p.RetentionCutoff(now); ok {
		t.Fatal("默认策略不应执行清理")
	}
	// 线上旧配置只有 retain_days、没有启用标记：不得开启清理
	oldLive := ParseNotifyPolicy(`{"enabled":true,"priorities":["1","2"],"muted_types":["6_1","6_2"],"dedupe_seconds":10,"retain_days":30,"quiet_start":"","quiet_end":""}`)
	if oldLive.RetentionMode != RetentionModeOff {
		t.Fatalf("旧配置仅含 retain_days 不得自动开启清理: %+v", oldLive)
	}
	if _, ok := oldLive.RetentionCutoff(now); ok {
		t.Fatal("旧配置不得触发清理")
	}
	// 按天数
	p = DefaultNotifyPolicy()
	p.RetentionMode = RetentionModeDays
	p.RetentionDays = 30
	if cutoff, ok := p.RetentionCutoff(now); !ok || !cutoff.Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("按天数清理截止时间错误: %v %v", cutoff, ok)
	}
	p.RetentionDays = 0
	if _, ok := p.RetentionCutoff(now); ok {
		t.Fatal("天数<=0 时不应清理")
	}
	// 超上限天数不得发生时间溢出导致误删
	p.RetentionDays = MaxRetentionDays + 1
	if _, ok := p.RetentionCutoff(now); ok {
		t.Fatal("超上限天数不应清理")
	}
	clamped := ParseNotifyPolicy(`{"retention_mode":"days","retention_days":999999999}`)
	if clamped.RetentionMode != RetentionModeDays || clamped.RetentionDays != MaxRetentionDays {
		t.Fatalf("超大天数应钳制到 %d: %+v", MaxRetentionDays, clamped)
	}
	if cutoff, ok := clamped.RetentionCutoff(now); !ok || cutoff.After(now.Add(-MaxRetentionDays*24*time.Hour)) || cutoff.Before(now.Add(-MaxRetentionDays*24*time.Hour)) {
		t.Fatalf("钳制后的截止时间错误: %v %v", cutoff, ok)
	}
	zeroDays := ParseNotifyPolicy(`{"retention_mode":"days","retention_days":0}`)
	if zeroDays.RetentionDays != DefaultRetentionDays {
		t.Fatalf("0 天应回落默认天数而非删光: %+v", zeroDays)
	}
	// 按指定日期：清理该日 00:00 之前；非法/未来日期不清理
	p = DefaultNotifyPolicy()
	p.RetentionMode = RetentionModeBefore
	p.RetentionBefore = "2026-12-01"
	want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	if cutoff, ok := p.RetentionCutoff(now); !ok || !cutoff.Equal(want) {
		t.Fatalf("按日期清理截止时间错误: %v %v", cutoff, ok)
	}
	p.RetentionBefore = "bad"
	if _, ok := p.RetentionCutoff(now); ok {
		t.Fatal("非法日期不应清理")
	}
	p.RetentionBefore = "2027-01-01"
	if _, ok := p.RetentionCutoff(now); ok {
		t.Fatal("未来日期不应清理（否则会删光现有告警）")
	}
	// 解析新字段
	parsed := ParseNotifyPolicy(`{"retention_mode":"before","retention_before":"2026-11-15","retention_days":45}`)
	if parsed.RetentionMode != RetentionModeBefore || parsed.RetentionBefore != "2026-11-15" || parsed.RetentionDays != 45 {
		t.Fatalf("清理字段解析错误: %+v", parsed)
	}
	// 兼容旧版 retention_enabled/retain_days
	legacy := ParseNotifyPolicy(`{"retention_enabled":true,"retain_days":45}`)
	if legacy.RetentionMode != RetentionModeDays || legacy.RetentionDays != 45 {
		t.Fatalf("旧版开启清理应映射为按天数: %+v", legacy)
	}
	legacyOff := ParseNotifyPolicy(`{"retention_enabled":false,"retain_days":30}`)
	if legacyOff.RetentionMode != RetentionModeOff {
		t.Fatalf("旧版关闭清理应映射为 off: %+v", legacyOff)
	}
	bad := ParseNotifyPolicy(`{"retention_mode":"weird"}`)
	if bad.RetentionMode != RetentionModeOff {
		t.Fatalf("非法清理模式应回落默认关闭: %+v", bad)
	}
}
