package api

import (
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/pkg/gbs"
	"github.com/ixugo/goddd/pkg/orm"
	"github.com/ixugo/goddd/pkg/reason"
)

// deviceRangeInput 设备录像接口统一在进入国标层前转换为秒。
type deviceRangeInput struct {
	ID   string `uri:"id" json:"-" binding:"required"`
	Type string `json:"type"`
	// QueryID 本次检索的操作身份（客户端生成，同通道唯一；仅录像目录查询使用）。
	// 进度轮询与分片合并都以它为准，与 SIP 协议层 SN 无关。
	QueryID string   `json:"query_id"`
	StartAt orm.Time `json:"start_at"`
	EndAt   orm.Time `json:"end_at"`
	// Deprecated: 兼容旧录像检索和回放、下载客户端。
	Start     orm.Time `json:"start"`
	End       orm.Time `json:"end"`
	StartTime orm.Time `json:"start_time"`
	EndTime   orm.Time `json:"end_time"`
}

func mergeTime(dst *orm.Time, values ...orm.Time) error {
	for _, v := range values {
		if v.IsZero() {
			continue
		}
		if !dst.IsZero() && !dst.Equal(v.Time) {
			return reason.ErrBadRequest.WithMsg("同一时间参数的新旧值不一致")
		}
		*dst = v
	}
	return nil
}

// validateQuerySpan 录像目录查询的最大时间跨度校验（避免长窗口拆出巨量分片；
// 常规 7 天/30 天查询不受影响，超限快速 400）。
func validateQuerySpan(start, end time.Time) error {
	if end.Sub(start) > gbs.MaxRecordQuerySpan {
		return reason.ErrBadRequest.WithMsg("查询时间跨度超出上限（最多 90 天）")
	}
	return nil
}

// validateQueryID 校验客户端生成的 query_id：仅字母、数字、下划线、短横线，最长 64 字符。
func validateQueryID(id string) error {
	if id == "" {
		return nil // 省略时由服务端生成
	}
	if len(id) > 64 {
		return reason.ErrBadRequest.WithMsg("query_id 过长（最多 64 字符）")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return reason.ErrBadRequest.WithMsg("query_id 格式不合法（仅允许字母、数字、下划线和短横线）")
	}
	return nil
}

func (in *deviceRangeInput) validate() error {
	if err := mergeTime(&in.StartAt, in.Start, in.StartTime); err != nil {
		return err
	}
	if err := mergeTime(&in.EndAt, in.End, in.EndTime); err != nil {
		return err
	}
	if in.StartAt.IsZero() || in.EndAt.IsZero() || in.StartAt.Unix() >= in.EndAt.Unix() {
		return reason.ErrBadRequest.WithMsg("请提供 start_at 和 end_at，结束时间必须晚于开始时间（秒精度）")
	}
	return nil
}

// bindRange 用 orm.Time 解析查询字符串，保留已弃用的毫秒参数。
func bindRange(c *gin.Context, start, end *orm.Time, required bool) error {
	q := c.Request.URL.Query()
	for _, field := range []struct {
		key string
		dst *orm.Time
	}{{"start", start}, {"end", end}} {
		for _, suffix := range []string{"_at", "_ms"} {
			key := field.key + suffix
			for _, s := range q[key] {
				var t orm.Time
				raw, _ := json.Marshal(s)
				if err := t.UnmarshalJSON(raw); err != nil || t.IsZero() {
					return reason.ErrBadRequest.WithMsg(key + " 时间格式错误")
				}
				if err := mergeTime(field.dst, t); err != nil {
					return err
				}
			}
		}
	}
	if !required && start.IsZero() && end.IsZero() {
		return nil
	}
	if start.IsZero() || end.IsZero() || !start.Before(end.Time) {
		return reason.ErrBadRequest.WithMsg("请提供 start_at 和 end_at，结束时间必须晚于开始时间")
	}
	return nil
}
