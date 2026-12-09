package sip

import (
	"strings"
	"testing"
)

func TestGetRecordInfoXMLType(t *testing.T) {
	const id = "34020000001320060101"

	body := string(GetRecordInfoXML(id, 123456, 0, 3600, ""))
	if !strings.Contains(body, "<Type>time</Type>") {
		t.Fatalf("空 recType 应默认 time，实际 XML:\n%s", body)
	}

	body = string(GetRecordInfoXML(id, 123456, 0, 3600, "event"))
	if !strings.Contains(body, "<Type>event</Type>") {
		t.Fatalf("recType=event 应写入 XML，实际 XML:\n%s", body)
	}

	// 关键元素齐全
	for _, want := range []string{"<CmdType>RecordInfo</CmdType>", "<SN>123456</SN>", "<DeviceID>" + id + "</DeviceID>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("XML 缺少 %s，实际:\n%s", want, body)
		}
	}
}
