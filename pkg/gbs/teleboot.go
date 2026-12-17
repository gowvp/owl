package gbs

import (
	"encoding/xml"
	"fmt"
	"sync/atomic"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

// teleBootSN 为每条远程重启命令分配序列号。
var teleBootSN atomic.Uint64

// teleBootRequest 描述 GB/T 28181 远程重启命令的 XML 字段。
type teleBootRequest struct {
	XMLName  xml.Name `xml:"Control"`
	CmdType  string   `xml:"CmdType"`
	SN       uint64   `xml:"SN"`
	DeviceID string   `xml:"DeviceID"`
	TeleBoot string   `xml:"TeleBoot"`
}

// TeleBoot 通过 SIP MESSAGE 发送远程重启命令，等待设备确认收到消息。
func (s *Server) TeleBoot(deviceID string) error {
	dev, ok := s.memoryStorer.Load(deviceID)
	if !ok || !dev.IsOnline || dev.Conn() == nil {
		return fmt.Errorf("设备离线或连接不可用")
	}
	body, err := xml.Marshal(teleBootRequest{
		CmdType:  "DeviceControl",
		SN:       teleBootSN.Add(1),
		DeviceID: deviceID,
		TeleBoot: "Boot",
	})
	if err != nil {
		return fmt.Errorf("编码远程重启命令失败: %w", err)
	}
	body = append([]byte("<?xml version=\"1.0\" encoding=\"GB2312\"?>\n"), body...)

	tx, err := s.wrapRequest(dev, sip.MethodMessage, &sip.ContentTypeXML, body)
	if err != nil {
		return fmt.Errorf("发送远程重启命令失败: %w", err)
	}
	if _, err := sipResponse(tx); err != nil {
		return fmt.Errorf("设备确认远程重启命令失败: %w", err)
	}
	return nil
}
