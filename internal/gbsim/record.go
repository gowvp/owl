package gbsim

import (
	"fmt"
	"net/textproto"
	"time"
)

// recordInfo returns one explicitly synthetic record over the requested
// interval. The simulator has no recording database and never exposes a
// local path. Playback loops the selected source regardless of this interval.
func (d *Device) recordInfo(h textproto.MIMEHeader, id string, sn uint64, startTime, endTime, kind string) {
	const layout = "2006-01-02T15:04:05"
	start, err1 := time.ParseInLocation(layout, startTime, time.Local)
	end, err2 := time.ParseInLocation(layout, endTime, time.Local)
	if err1 != nil || err2 != nil || !end.After(start) || start.Unix() < 0 {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	d.reply(h, "200 OK", "", "")
	count, item := 0, ""
	if d.source != nil && (kind == "" || kind == "time" || kind == "all") {
		for _, ch := range d.state.Channels {
			if ch.ID == id && ch.Online {
				count = 1
				item = fmt.Sprintf("<Item><DeviceID>%s</DeviceID><Name>模拟录像（循环视频）</Name><FilePath>simulator-loop.mp4</FilePath><Address>Owl Simulator</Address><StartTime>%s</StartTime><EndTime>%s</EndTime><Secrecy>0</Secrecy><Type>time</Type></Item>", id, start.Format(layout), end.Format(layout))
				break
			}
		}
	}
	payload := fmt.Sprintf("<SumNum>%d</SumNum><RecordList Num=\"%d\">%s</RecordList>", count, count, item)
	d.sendXML("Response", "RecordInfo", sn, id, payload)
	d.log("模拟录像查询 · %d 条", count)
}
