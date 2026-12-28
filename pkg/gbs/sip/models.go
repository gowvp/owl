package sip

import (
	"fmt"
	"strings"
	"time"
)

// DefaultProtocol DefaultProtocol
var DefaultProtocol = "udp"

// DefaultSipVersion DefaultSipVersion
var DefaultSipVersion = "SIP/2.0"

// Port number
type Port uint16

// NewPort NewPort
func NewPort(port int) *Port {
	newPort := Port(port)
	return &newPort
}

// Clone clone
func (port *Port) Clone() *Port {
	if port == nil {
		return nil
	}
	newPort := *port
	return &newPort
}

func (port *Port) String() string {
	if port == nil {
		return ""
	}
	return fmt.Sprintf("%d", *port)
}

// Equals Equals
func (port *Port) Equals(other any) bool {
	if p, ok := other.(*Port); ok {
		return Uint16PtrEq((*uint16)(port), (*uint16)(p))
	}

	return false
}

// MaybeString  wrapper
type MaybeString interface {
	String() string
	Equals(other any) bool
}

// String string
type String struct {
	Str string
}

func (str String) String() string {
	return str.Str
}

// Equals Equals
func (str String) Equals(other any) bool {
	if v, ok := other.(String); ok {
		return str.Str == v.Str
	}

	return false
}

// ContentTypeSDP SDP contenttype
var ContentTypeSDP = ContentType("APPLICATION/SDP")

// ContentTypeXML XML contenttype
var ContentTypeXML = ContentType("Application/MANSCDP+xml")

var (
	// CatalogXML 获取设备列表xml样式
	CatalogXML = `<?xml version="1.0" encoding="GB2312"?>
<Query>
<CmdType>Catalog</CmdType>
<SN>%d</SN>
<DeviceID>%s</DeviceID>
</Query>
`
	// RecordInfoXML 获取录像文件列表xml样式
	// Type 取值见 GB/T 28181-2022 A.2.4.5：all/time/alarm/manual（event 为历史别名，由上层归一化为 alarm）
	RecordInfoXML = `<?xml version="1.0" encoding="GB2312"?>
<Query>
<CmdType>RecordInfo</CmdType>
<SN>%d</SN>
<DeviceID>%s</DeviceID>
<StartTime>%s</StartTime>
<EndTime>%s</EndTime>
<Secrecy>0</Secrecy>
<Type>%s</Type>
</Query>
`
	// DeviceInfoXML 查询设备详情xml样式
	DeviceInfoXML = `<?xml version="1.0" encoding="GB2312"?>
<Query>
<CmdType>DeviceInfo</CmdType>
<SN>%d</SN>
<DeviceID>%s</DeviceID>
</Query>
`
	// AlarmResponseXML 报警通知应答xml样式（GB/T 28181-2022 9.4.3.2 / A.2.6.3）
	// CmdType 固定 Alarm；SN、DeviceID 回显报警事件通知命令原值；Result 取值 OK/ERROR
	AlarmResponseXML = `<?xml version="1.0" encoding="GB2312"?>
<Response>
<CmdType>Alarm</CmdType>
<SN>%d</SN>
<DeviceID>%s</DeviceID>
<Result>%s</Result>
</Response>
`
)

// GetDeviceInfoXML 获取设备详情指令
func GetDeviceInfoXML(id string) []byte {
	return fmt.Appendf(nil, DeviceInfoXML, RandInt(100000, 999999), id)
}

// GetCatalogXML 获取NVR下设备列表指令
func GetCatalogXML(id string) []byte {
	return fmt.Appendf(nil, CatalogXML, RandInt(100000, 999999), id)
}

// GetRecordInfoXML 获取录像文件列表指令
// id 为录像归属的国标编码：NVR 子通道传通道编码，直连设备传设备编码
// recType 取值 all/time/alarm/manual（GB/T 28181-2022 A.2.4.5），空值默认 time
func GetRecordInfoXML(id string, sceqNo int, start, end int64, recType string) []byte {
	if recType == "" {
		recType = "time"
	}
	return fmt.Appendf(nil, RecordInfoXML, sceqNo, id, time.Unix(start, 0).Format("2006-01-02T15:04:05"), time.Unix(end, 0).Format("2006-01-02T15:04:05"), recType)
}

// GetAlarmResponseXML 构造报警通知应答命令（GB/T 28181-2022 9.4.3.2 / A.2.6.3）。
// sn、deviceID 回显收到的报警事件通知命令原值；result 取值 OK/ERROR（tg:resultType）。
func GetAlarmResponseXML(sn int, deviceID string, result string) []byte {
	return fmt.Appendf(nil, AlarmResponseXML, sn, deviceID, result)
}

// RFC3261BranchMagicCookie RFC3261BranchMagicCookie
const RFC3261BranchMagicCookie = "z9hG4bK"

// GenerateBranch returns random unique branch ID.
func GenerateBranch() string {
	return strings.Join([]string{
		RFC3261BranchMagicCookie,
		RandString(32),
	}, "")
}
