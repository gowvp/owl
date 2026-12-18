package api

// 报警方式/级别/类型的标准中文名（GB/T 28181-2022 A.2.5.3），用于 WebSocket 推送文案。
// 前端 gb-alarms.tsx 有自己的 i18n 映射；这里是最小集合，仅用于通知文本。

var alarmMethodNames = map[string]string{
	"1": "电话报警", "2": "设备报警", "3": "短信报警", "4": "GPS报警",
	"5": "视频报警", "6": "设备故障报警", "7": "其他报警",
}

var alarmPriorityNames = map[string]string{
	"1": "一级警情", "2": "二级警情", "3": "三级警情", "4": "四级警情",
}

// alarmTypeNames key 为「方式_类型」，取值随报警方式变化
var alarmTypeNames = map[string]string{
	"2_1": "视频丢失", "2_2": "设备防拆", "2_3": "存储磁盘满", "2_4": "设备高温", "2_5": "设备低温",
	"5_1": "人工视频报警", "5_2": "运动目标检测", "5_3": "遗留物检测", "5_4": "物体移除检测",
	"5_5": "线检测", "5_6": "入侵检测", "5_7": "逆行检测", "5_8": "排队检测", "5_9": "流量统计",
	"5_10": "密度检测", "5_11": "视频异常检测", "5_12": "快速移动", "5_13": "图像遮挡",
	"6_1": "存储磁盘故障", "6_2": "存储风扇故障",
}

// alarmTypeDisplay 返回报警类型展示名：已知映射用中文名，否则回退原始编码
func alarmTypeDisplay(method, typ string) string {
	if typ == "" {
		return ""
	}
	if name, ok := alarmTypeNames[method+"_"+typ]; ok {
		return name
	}
	return typ
}

// alarmDisplayName 组装推送文案里的报警摘要（方式 + 类型 + 参数/描述）
func alarmDisplayName(method, typ, param, desc string) string {
	out := alarmMethodNames[method]
	if out == "" {
		out = method
	}
	if t := alarmTypeDisplay(method, typ); t != "" {
		out += "/" + t
	}
	if param != "" {
		out += "(" + param + ")"
	} else if desc != "" {
		out += "(" + desc + ")"
	}
	return out
}
