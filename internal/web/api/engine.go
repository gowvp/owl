package api

import (
	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/core/sms"
)

// engineStatus 查询选择和实际连接状态，方便区分远端离线与本地回退。
func (a SmsAPI) engineStatus(_ *gin.Context, _ *struct{}) (sms.EngineStatus, error) {
	return a.smsCore.EngineStatus(), nil
}

// switchEngine 接收用户确认后的目标，切换完成后返回实际状态。
func (a SmsAPI) switchEngine(_ *gin.Context, in *struct {
	Mode    sms.EngineMode `json:"mode" binding:"required,max=10"`
	Confirm bool           `json:"confirm"`
}) (sms.EngineStatus, error) {
	return a.smsCore.SwitchEngine(in.Mode, in.Confirm)
}
