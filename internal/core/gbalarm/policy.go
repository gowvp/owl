package gbalarm

import (
	"encoding/json"
	"strings"
	"time"
)

// NotifyPolicyID 报警通知策略在 metadatas 表中的 ID。
// 复用平台通用 metadata 存储（GET/POST /metadatas/gb_alarm_notify），
// 前端报警中心据此配置“哪些级别/方式/类型要通知、哪些静默”。
const NotifyPolicyID = "gb_alarm_notify"

// NotifyPolicy 报警通知策略（仅影响 WebSocket 通知，不影响告警入库）
type NotifyPolicy struct {
	// Enabled 通知总开关；false 时报警只入库不推送
	Enabled bool `json:"enabled"`
	// Priorities 允许通知的报警级别（"1"~"4"），空=全部
	Priorities []string `json:"priorities"`
	// MutedTypes 静默的“方式_类型”组合（如 "5_2" 运动目标检测），运行时命中则不通知
	MutedTypes []string `json:"muted_types"`
	// DedupeSeconds 同一设备+方式+类型的通知合并窗口（秒），0=不合并
	DedupeSeconds int `json:"dedupe_seconds"`
	// RetentionEnabled 是否启用保留清理。默认 false：必须管理员显式打开，
	// 升级的老实例（没有任何配置、或旧版本前端只存了 retain_days）都不会自动删历史告警。
	RetentionEnabled bool `json:"retention_enabled"`
	// RetainDays 告警记录保留天数；配合 RetentionEnabled 使用，<=0 时也不清理
	RetainDays int `json:"retain_days"`
	// QuietStart/QuietEnd 免打扰时段 "HH:MM"（跨午夜支持），二者为空表示不启用
	QuietStart string `json:"quiet_start"`
	QuietEnd   string `json:"quiet_end"`
}

// DefaultNotifyPolicy 默认策略：全部通知、同类 10 秒合并、不自动清理历史告警（0=关闭）、不设免打扰。
// 为什么默认关闭自动清理：老实例升级时没有任何保留策略配置，若默认 30 天会在启动后立即删除历史
// 告警；清理必须由管理员在告警通知设置中明确开启（写入 retain_days>0）。
func DefaultNotifyPolicy() NotifyPolicy {
	return NotifyPolicy{
		Enabled:       true,
		Priorities:    []string{"1", "2", "3", "4"},
		DedupeSeconds:    10,
		RetentionEnabled: false,
		RetainDays:       30,
	}
}

// ShouldCleanup 返回是否应执行历史告警清理及保留天数。
// 只有管理员显式启用（retention_enabled=true）且天数 >0 才返回 enabled=true。
func (p NotifyPolicy) ShouldCleanup() (days int, enabled bool) {
	if !p.RetentionEnabled || p.RetainDays <= 0 {
		return 0, false
	}
	return p.RetainDays, true
}

// ParseNotifyPolicy 解析 metadata.ext 里的 JSON；空串/非法 JSON 回落默认值。
// 逐字段合并：JSON 里缺失的字段沿用默认值，避免老前端只存部分字段时把其它配置清零。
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
	if v, ok := raw["enabled"]; ok {
		_ = json.Unmarshal(v, &out.Enabled)
	}
	if v, ok := raw["priorities"]; ok {
		_ = json.Unmarshal(v, &out.Priorities)
	}
	if v, ok := raw["muted_types"]; ok {
		_ = json.Unmarshal(v, &out.MutedTypes)
	}
	if v, ok := raw["dedupe_seconds"]; ok {
		_ = json.Unmarshal(v, &out.DedupeSeconds)
	}
	if v, ok := raw["retention_enabled"]; ok {
		_ = json.Unmarshal(v, &out.RetentionEnabled)
	}
	if v, ok := raw["retain_days"]; ok {
		_ = json.Unmarshal(v, &out.RetainDays)
	}
	if v, ok := raw["quiet_start"]; ok {
		_ = json.Unmarshal(v, &out.QuietStart)
	}
	if v, ok := raw["quiet_end"]; ok {
		_ = json.Unmarshal(v, &out.QuietEnd)
	}
	if out.DedupeSeconds < 0 {
		out.DedupeSeconds = 0
	}
	return out
}

// ShouldNotify 判断某条报警（设备+方式+类型+级别，时间）是否应发通知。
func (p NotifyPolicy) ShouldNotify(priority, method, alarmType string, at time.Time) bool {
	if !p.Enabled {
		return false
	}
	if len(p.Priorities) > 0 && !containsString(p.Priorities, priority) {
		return false
	}
	key := method + "_" + alarmType
	if alarmType != "" && containsString(p.MutedTypes, key) {
		return false
	}
	if p.inQuietHours(at) {
		return false
	}
	return true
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
