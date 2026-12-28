package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/pkg/gbs"
	"github.com/ixugo/goddd/pkg/reason"
)

// TestRecordQueryErrorMapping 接口层错误回落：国标层哨兵错误/发送级错误必须转成带 msg 的 reason 错误，
// 否则 web.Fail 只输出 trace_id，前端拿不到任何提示。
func TestRecordQueryErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"设备离线", gbs.ErrDeviceOffline, 400, "设备离线，无法查询设备录像目录"},
		{"时间范围非法", gbs.ErrRecordRangeInvalid, 400, "录像查询时间范围不合法"},
		{"发送级错误", errors.New("no connection"), 400, "录像目录查询失败：no connection"},
	}
	for _, tc := range cases {
		got := recordQueryError(tc.err)
		ri, ok := got.(reason.ErrorInfoer)
		if !ok {
			t.Fatalf("%s: 应返回 reason 错误，实际 %T", tc.name, got)
		}
		if ri.GetHTTPCode() != tc.code || ri.GetMessage() != tc.msg {
			t.Fatalf("%s: 期望 %d/%q，实际 %d/%q", tc.name, tc.code, tc.msg, ri.GetHTTPCode(), ri.GetMessage())
		}
	}

	// 已经是 reason 错误的（超时/排队）保持原样，不要二次包装丢失 reason
	orig := reason.ErrUsedLogic.WithMsg("录像目录查询超时：xxx")
	if got := recordQueryError(orig); got != orig {
		t.Fatalf("reason 错误应原样透传，实际 %v", got)
	}
}

// TestValidateQueryID 客户端生成的 query_id 格式校验：允许省略（服务端生成），
// 仅字母/数字/下划线/短横线，最长 64 字符；非法值 400 带 msg。
func TestValidateQueryID(t *testing.T) {
	for _, id := range []string{"", "q-1", "abc_DEF-123", strings.Repeat("a", 64)} {
		if err := validateQueryID(id); err != nil {
			t.Fatalf("合法 query_id %q 不应报错: %v", id, err)
		}
	}
	for _, id := range []string{"x|y", "含中文", "a b", "a/b", strings.Repeat("a", 65)} {
		err := validateQueryID(id)
		ri, ok := err.(reason.ErrorInfoer)
		if !ok || ri.GetHTTPCode() != 400 || ri.GetMessage() == "" {
			t.Fatalf("非法 query_id %q 应返回带 msg 的 400 reason 错误，实际 %v", id, err)
		}
	}
}

// TestValidateQuerySpan 查询跨度上限校验：常规 7 天/30 天/90 天通过，超出返回 400 + msg（快速失败）。
func TestValidateQuerySpan(t *testing.T) {
	now := time.Now()
	for _, d := range []time.Duration{24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour, gbs.MaxRecordQuerySpan} {
		if err := validateQuerySpan(now, now.Add(d)); err != nil {
			t.Fatalf("跨度 %s 应通过校验: %v", d, err)
		}
	}
	err := validateQuerySpan(now, now.Add(100*24*time.Hour))
	ri, ok := err.(reason.ErrorInfoer)
	if !ok || ri.GetHTTPCode() != 400 || !strings.Contains(ri.GetMessage(), "跨度") {
		t.Fatalf("超出最大跨度应返回带 msg 的 400 reason 错误，实际 %v", err)
	}
}
