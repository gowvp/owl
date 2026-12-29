package gbsim

import (
	"fmt"
	"net/textproto"
	"strings"
	"time"
)

const recordSegment = 5 * time.Minute
const maxRecordRange = 3 * 24 * time.Hour

// Synthetic recordings use a stable five-minute grid. Query intervals are
// half-open; the first and last items are clipped to the requested boundaries.
func (d *Device) recordInfo(h textproto.MIMEHeader, id string, sn uint64, startTime, endTime, kind string) {
	const layout = "2006-01-02T15:04:05"
	start, err1 := time.ParseInLocation(layout, startTime, time.Local)
	end, err2 := time.ParseInLocation(layout, endTime, time.Local)
	if err1 != nil || err2 != nil || !end.After(start) || start.Unix() < 0 || end.Sub(start) > maxRecordRange {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	d.reply(h, "200 OK", "", "")
	var items []string
	if d.source != nil && (kind == "" || kind == "time" || kind == "all") {
		for _, ch := range d.state.Channels {
			if ch.ID != id || !ch.Online {
				continue
			}
			for slot := start.Truncate(recordSegment); slot.Before(end); slot = slot.Add(recordSegment) {
				a, b := slot, slot.Add(recordSegment)
				if a.Before(start) {
					a = start
				}
				if b.After(end) {
					b = end
				}
				items = append(items, fmt.Sprintf("<Item><DeviceID>%s</DeviceID><Name>模拟录像（循环视频）</Name><FilePath>simulator-%d.mp4</FilePath><Address>Owl Simulator</Address><StartTime>%s</StartTime><EndTime>%s</EndTime><Secrecy>0</Secrecy><Type>time</Type></Item>", id, slot.Unix(), a.Format(layout), b.Format(layout)))
			}
			break
		}
	}
	// Keep each XML response small, including on connected UDP; SumNum is the
	// entire query result, RecordList Num is only this response's item count.
	sendPage := func(page []string) {
		payload := fmt.Sprintf("<SumNum>%d</SumNum><RecordList Num=\"%d\">%s</RecordList>", len(items), len(page), strings.Join(page, ""))
		d.sendXML("Response", "RecordInfo", sn, id, payload)
	}
	if len(items) == 0 {
		sendPage(nil)
	}
	for i := 0; i < len(items); i += 3 {
		sendPage(items[i:min(i+3, len(items))])
	}
	d.log("模拟录像查询 · %d 条", len(items))
}
