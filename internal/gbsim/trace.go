package gbsim

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
)

// traceSIP is called with d.mu held (or before the device starts). Never
// retain raw peer headers, XML, SDP, authentication fields or reason strings.
func (d *Device) traceSIP(direction, cseq, call, status, purpose string) {
	seq, method := "-", "OTHER"
	fields := strings.Fields(cseq)
	if len(fields) == 2 {
		if n, err := strconv.ParseUint(fields[0], 10, 32); err == nil {
			seq = strconv.FormatUint(n, 10)
		}
		switch fields[1] {
		case "REGISTER", "MESSAGE", "SUBSCRIBE", "NOTIFY", "INVITE", "ACK", "BYE", "CANCEL", "INFO", "OPTIONS":
			method = fields[1]
		}
	}
	if status != "" {
		code, _, _ := strings.Cut(status, " ")
		if n, err := strconv.ParseUint(code, 10, 16); err == nil && n >= 100 && n <= 699 {
			method = fmt.Sprintf("%d %s", n, method)
		} else {
			method = "无效状态 " + method
		}
	}
	if purpose != "" {
		method += " · " + purpose
	}
	d.log("SIP %s %s · CSeq=%s · dialog=%s", direction, method, seq, traceDialog(call))
}

func traceDialog(call string) string {
	sum := sha256.Sum256([]byte(call))
	return fmt.Sprintf("%x", sum[:6])
}

func traceCommand(cmd string) string {
	switch cmd {
	case "Catalog", "Keepalive", "DeviceInfo", "DeviceStatus", "ConfigDownload", "DeviceControl", "RecordInfo", "DeviceConfig", "MobilePosition", "PTZPosition", "PresetQuery", "HomePositionQuery", "CruiseTrackListQuery", "CruiseTrackQuery":
		return cmd
	default:
		return "其他命令"
	}
}
