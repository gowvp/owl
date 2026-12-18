package api

import (
	"encoding/json"

	"github.com/gin-gonic/gin"
	"github.com/ixugo/goddd/pkg/orm"
	"github.com/ixugo/goddd/pkg/reason"
)

// deviceRangeInput 设备录像接口统一在进入国标层前转换为秒。
type deviceRangeInput struct {
	ID      string   `uri:"id" json:"-" binding:"required"`
	Type    string   `json:"type"`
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
