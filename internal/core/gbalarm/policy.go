package gbalarm

import (
	"encoding/json"
	"strings"
	"time"
)

// NotifyPolicyID 报警通知策略在 metadatas 表中的 ID。
// 复用平台通用 metadata 存储（GET/POST /metadatas/gb_alarm_notify），
// 前端「报警通知」设置据此配置哪些级别/类型要通知、哪些静默。
const NotifyPolicyID = "gb_alarm_notify"

// PriorityUnknown 未分级：设备未填写 AlarmPriority 或取值不在 1~4 之间时归入该级别。
const PriorityUnknown = "unknown"

// 历史告警清理模式。
const (
	RetentionModeOff    = "off"    // 不自动清理
	RetentionModeDays   = "days"   // 保留最近 N 天
	RetentionModeBefore = "before" // 清理指定日期（YYYY-MM-DD）00:00 之前的记录
	// DefaultRetentionDays 选择「按天数」时的默认保留天数（沿用原有 100 天保留策略）
	DefaultRetentionDays = 100
	// MaxRetentionDays 保留天数上限，防止超大数据导致时间计算溢出/误删
	MaxRetentionDays = 3650
)

// AllPriorities 默认允许通知的全部级别（1~4 与未分级）
func AllPriorities() []string { return []string{"1", "2", "3", "4", PriorityUnknown} }

// NotifyChannel 单个通知通道的等级规则：
// Site 为站内弹窗（WebSocket），Webhook 为设备推送机器人（Webhook 地址）。
type NotifyChannel struct {
	// Priorities 允许通知的报警级别（"1"~"4" 与 unknown）；空表示该通道不通知任何级别
	Priorities []string `json:"priorities"`
}

// NotifyPolicy 报警通知策略（只影响通知，不影响告警入库）。
type NotifyPolicy struct {
	// Enabled 通知总开关；false 时任何通道都不发送通知（报警仍入库）
	Enabled bool `json:"enabled"`
	// Site 站内弹窗（WebSocket）通知的等级规则
	Site NotifyChannel `json:"site"`
	// Webhook Webhook 通知（设备推送机器人）的等级规则
	Webhook NotifyChannel `json:"webhook"`
	// MutedTypes 静默的「方式_类型」组合（如 5_2 运动目标检测），两个通道共用
	MutedTypes []string `json:"muted_types"`
	// DedupeSeconds 同一通道+设备+方式+类型的通知合并窗口（秒），0=不合并
	DedupeSeconds int `json:"dedupe_seconds"`
	// QuietStart/QuietEnd 免打扰时段 "HH:MM"（跨午夜支持），二者为空表示不启用
	QuietStart string `json:"quiet_start"`
	QuietEnd   string `json:"quiet_end"`
	// RetentionMode 历史告警清理模式：off 关闭 / days 保留最近 N 天 / before 清理指定日期之前；
	// 默认 off：必须管理员在设置中显式开启清理才会删除旧告警，避免升级后自动删数据。
	RetentionMode string `json:"retention_mode"`
	// RetentionDays 保留最近天数（RetentionMode=days 生效）
	RetentionDays int `json:"retention_days"`
	// RetentionBefore 清理截止日期 YYYY-MM-DD（RetentionMode=before 生效，清理该日 00:00 之前的记录）
	RetentionBefore string `json:"retention_before"`
}

// validRetentionDays 保留天数必须是 1~MaxRetentionDays 的整数，其余一律视为无效配置。
func validRetentionDays(days int) bool { return days >= 1 && days <= MaxRetentionDays }

// DefaultNotifyPolicy 默认策略：站内与 webhook 均通知全部级别、不合并（0 秒）、不设免打扰
// （保持升级前逐条通知的行为）；历史告警清理默认关闭（retention_mode=off），避免未配置的
// 实例自动删除旧告警；管理员显式选择按天数时使用默认 100 天。
func DefaultNotifyPolicy() NotifyPolicy {
	return NotifyPolicy{
		Enabled:         true,
		Site:            NotifyChannel{Priorities: AllPriorities()},
		Webhook:         NotifyChannel{Priorities: AllPriorities()},
		DedupeSeconds:   0,
		RetentionMode:   RetentionModeOff,
		RetentionDays:   DefaultRetentionDays,
		RetentionBefore: "",
	}
}

// RetentionCutoff 按清理策略计算本轮清理的截止时间（严格早于该时间的告警会被删除）。
// ok=false 表示本轮不清理：模式为关闭、天数<=0、日期为空/非法，或选择了未来日期
// （未来日期若不拦截，会把当前所有告警一次删光）。
func (p NotifyPolicy) RetentionCutoff(now time.Time) (cutoff time.Time, ok bool) {
	switch p.RetentionMode {
	case RetentionModeDays:
		if !validRetentionDays(p.RetentionDays) {
			return time.Time{}, false
		}
		return now.Add(-time.Duration(p.RetentionDays) * 24 * time.Hour), true
	case RetentionModeBefore:
		date := strings.TrimSpace(p.RetentionBefore)
		if date == "" {
			return time.Time{}, false
		}
		t, err := time.ParseInLocation("2006-01-02", date, now.Location())
		if err != nil || t.After(now) {
			return time.Time{}, false
		}
		return t, true
	default:
		return time.Time{}, false
	}
}

// PriorityBucket 归并报警级别：合法 1~4 原样返回，其余（空/非法）统一归入 unknown。
func PriorityBucket(priority string) string {
	switch s := strings.TrimSpace(priority); s {
	case "1", "2", "3", "4":
		return s
	default:
		return PriorityUnknown
	}
}

// ShouldNotifySite 站内弹窗（WebSocket）是否应通知该条报警。
func (p NotifyPolicy) ShouldNotifySite(priority, method, alarmType string, at time.Time) bool {
	return p.shouldNotify(p.Site, priority, method, alarmType, at)
}

// ShouldNotifyWebhook Webhook 通知（设备推送机器人）是否应通知该条报警。
func (p NotifyPolicy) ShouldNotifyWebhook(priority, method, alarmType string, at time.Time) bool {
	return p.shouldNotify(p.Webhook, priority, method, alarmType, at)
}

func (p NotifyPolicy) shouldNotify(ch NotifyChannel, priority, method, alarmType string, at time.Time) bool {
	if !p.Enabled {
		return false
	}
	if !containsString(ch.Priorities, PriorityBucket(priority)) {
		return false
	}
	if alarmType != "" && containsString(p.MutedTypes, method+"_"+alarmType) {
		return false
	}
	if p.inQuietHours(at) {
		return false
	}
	return true
}

// ParseNotifyPolicy 解析 metadata.ext 里的 JSON；空串/非法 JSON 回落默认值。
// 逐字段合并：JSON 里缺失的字段沿用默认值，避免老前端只存部分字段时把其它配置清零。
// 兼容旧版结构：站内级别/静默类型直接写在顶层（priorities/muted_types）时按站内规则读取。
func ParseNotifyPolicy(ext string) NotifyPolicy {
	out := DefaultNotifyPolicy()
	ext = strings.TrimSpace(ext)
	if ext == "" || ext == "{}" {
		return out
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(ext), &raw); err != nil {
		return out
	}
	if v, ok := raw["site"]; ok {
		out.Site = parseNotifyChannel(v, out.Site)
	}
	if v, ok := raw["priorities"]; ok {
		// 旧版顶层 priorities 即站内级别
		var pr []string
		if json.Unmarshal(v, &pr) == nil && pr != nil {
			out.Site.Priorities = pr
		}
	}
	if v, ok := raw["webhook"]; ok {
		out.Webhook = parseNotifyChannel(v, out.Webhook)
	}
	if v, ok := raw["enabled"]; ok {
		_ = json.Unmarshal(v, &out.Enabled)
	}
	if v, ok := raw["muted_types"]; ok {
		_ = json.Unmarshal(v, &out.MutedTypes)
	}
	if v, ok := raw["dedupe_seconds"]; ok {
		_ = json.Unmarshal(v, &out.DedupeSeconds)
	}
	if v, ok := raw["quiet_start"]; ok {
		_ = json.Unmarshal(v, &out.QuietStart)
	}
	if v, ok := raw["quiet_end"]; ok {
		_ = json.Unmarshal(v, &out.QuietEnd)
	}
	// 清理策略严格解析：只有显式且有效的配置才启用清理；非法/缺失一律按关闭处理，绝不回落 100 天。
	if v, ok := raw["retention_days"]; ok {
		var days int
		if json.Unmarshal(v, &days) == nil && validRetentionDays(days) {
			out.RetentionDays = days
		}
	}
	if v, ok := raw["retention_before"]; ok {
		var before string
		if json.Unmarshal(v, &before) == nil {
			out.RetentionBefore = strings.TrimSpace(before)
		}
	}
	if v, ok := raw["retention_mode"]; ok {
		var mode string
		if json.Unmarshal(v, &mode) == nil {
			switch mode {
			case RetentionModeOff:
				out.RetentionMode = RetentionModeOff
			case RetentionModeDays:
				// 仅当 retention_days 为 1~MaxRetentionDays 的整数时才启用
				var days int
				if dv, ok := raw["retention_days"]; ok && json.Unmarshal(dv, &days) == nil && validRetentionDays(days) {
					out.RetentionMode = RetentionModeDays
					out.RetentionDays = days
				}
			case RetentionModeBefore:
				// 日期必须是合法 YYYY-MM-DD；未来日期由 RetentionCutoff 跳过执行
				if out.RetentionBefore != "" {
					if _, err := time.ParseInLocation("2006-01-02", out.RetentionBefore, time.Local); err == nil {
						out.RetentionMode = RetentionModeBefore
					}
				}
			}
		}
	} else if v, ok := raw["retention_enabled"]; ok {
		// 兼容旧版 retention_enabled/retain_days：仅 enabled=true 且 retain_days 有效才启用，否则关闭
		var enabled bool
		if json.Unmarshal(v, &enabled) == nil && enabled {
			var days int
			if dv, ok := raw["retain_days"]; ok && json.Unmarshal(dv, &days) == nil && validRetentionDays(days) {
				out.RetentionMode = RetentionModeDays
				out.RetentionDays = days
			}
		}
	}
	if out.DedupeSeconds < 0 {
		out.DedupeSeconds = 0
	}
	return out
}

// parseNotifyChannel 解析单个通道规则；只覆盖 JSON 中出现的字段，缺失字段沿用默认值。
func parseNotifyChannel(v json.RawMessage, def NotifyChannel) NotifyChannel {
	out := def
	var m map[string]json.RawMessage
	if json.Unmarshal(v, &m) != nil {
		return out
	}
	if pv, ok := m["priorities"]; ok {
		var pr []string
		if json.Unmarshal(pv, &pr) == nil {
			if pr == nil {
				pr = []string{}
			}
			out.Priorities = pr
		}
	}
	return out
}

// inQuietHours 判断 time 是否落在免打扰时段内（支持跨午夜，如 22:00–07:00）
func (p NotifyPolicy) inQuietHours(at time.Time) bool {
	start, ok1 := parseHM(p.QuietStart)
	end, ok2 := parseHM(p.QuietEnd)
	if !ok1 || !ok2 || start == end {
		return false
	}
	now := at.Hour()*60 + at.Minute()
	if start < end {
		return now >= start && now < end
	}
	// 跨午夜
	return now >= start || now < end
}

func parseHM(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
