package gbalarm

import (
	"github.com/ixugo/goddd/pkg/orm"
	"github.com/ixugo/goddd/pkg/web"
)

// ListGBAlarmInput 报警事件分页查询参数
type ListGBAlarmInput struct {
	web.PagerFilter
	StartAt       orm.Time `form:"-"`
	EndAt         orm.Time `form:"-"`
	DID           string   `form:"did"`            // 设备 ID
	DeviceID      string   `form:"device_id"`      // 国标设备编码
	AlarmMethod   string   `form:"alarm_method"`   // 报警方式
	AlarmPriority string   `form:"alarm_priority"` // 报警级别
}

// GetGBAlarmInput 按 ID 查询参数
type GetGBAlarmInput struct {
	ID int64 `uri:"id" binding:"required"`
}

// CreateGBAlarmInput 新增报警事件参数（由报警分发函数填充，不经 HTTP 请求体）
type CreateGBAlarmInput struct {
	DID              string `json:"-"` // 设备 ID (分发函数解析)
	DeviceID         string `json:"-"` // 国标设备编码
	AlarmPriority    string `json:"-"`
	AlarmTime        string `json:"-"`
	AlarmMethod      string `json:"-"`
	AlarmDescription string `json:"-"`
	Longitude        string `json:"-"`
	Latitude         string `json:"-"`
	AlarmType        string `json:"-"`
	AlarmTypeParam   string `json:"-"`
	SN               int    `json:"-"`
}
