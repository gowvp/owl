package gbalarm

import (
	"fmt"

	"github.com/ixugo/goddd/pkg/orm"
)

// GBAlarm GB/T 28181-2022 9.4 报警事件记录（gb_alarms 表）。
// 字段与标准 A.2.5.3 报警事件通知命令一一对应：设备编码（DeviceID）、报警级别
// （AlarmPriority）、报警时间（AlarmTime）、报警方式（AlarmMethod）、经度（Longitude）、
// 纬度（Latitude）、扩展报警类型（AlarmType）、报警类型参数（AlarmTypeParam）、
// 命令序列号（SN）。DID 为平台侧解析的 devices.id（解析失败为空，不影响记录）。
type GBAlarm struct {
	ID               int64    `gorm:"primaryKey" json:"id"` // 事件 ID
	DID              string   `gorm:"column:did;notNull;default:'';comment:设备 ID (devices 表的 id)" json:"did"`
	DeviceID         string   `gorm:"column:device_id;notNull;default:'';comment:报警源设备国标编码" json:"device_id"`
	AlarmPriority    string   `gorm:"column:alarm_priority;notNull;default:'';comment:报警级别(1-一级警情~4-四级警情)" json:"alarm_priority"`
	AlarmTime        string   `gorm:"column:alarm_time;notNull;default:'';comment:设备上报报警时间(原始字符串)" json:"alarm_time"`
	AlarmMethod      string   `gorm:"column:alarm_method;notNull;default:'';comment:报警方式(1电话2设备3短信4GPS5视频6设备故障7其他)" json:"alarm_method"`
	Longitude        string   `gorm:"column:longitude;notNull;default:'';comment:经度" json:"longitude"`
	Latitude         string   `gorm:"column:latitude;notNull;default:'';comment:纬度" json:"latitude"`
	AlarmDescription string   `gorm:"column:alarm_description;notNull;default:'';comment:报警描述" json:"alarm_description"`
	AlarmType        string   `gorm:"column:alarm_type;notNull;default:'';comment:扩展报警类型" json:"alarm_type"`
	AlarmTypeParam   string   `gorm:"column:alarm_type_param;notNull;default:'';comment:报警类型参数" json:"alarm_type_param"`
	SN               int      `gorm:"column:sn;notNull;default:0;comment:命令序列号" json:"sn"`
	CreatedAt        orm.Time `gorm:"column:created_at;index:idx_gb_alarms_created_at;notNull;default:CURRENT_TIMESTAMP;comment:平台接收时间" json:"created_at"`
}

// TableName database table name
func (*GBAlarm) TableName() string {
	return "gb_alarms"
}

// CacheKey 缓存主键，必须唯一
func (e *GBAlarm) CacheKey() string {
	return fmt.Sprintf("%d", e.ID)
}
