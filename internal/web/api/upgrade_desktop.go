//go:build desktop

package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
)

type checkVersionOutput struct {
	HasNewVersion  bool   `json:"has_new_version"`
	CurrentVersion string `json:"current_version"`
	NewVersion     string `json:"new_version"`
	Description    string `json:"description"`
}

func (uc *Usecase) registerUpgrade(r *gin.Engine, auth gin.HandlerFunc) {
	r.GET("/app/version/check", web.WrapH(uc.checkVersion))
	r.GET("/app/desktop/version/check", auth, uc.checkDesktopVersion)
	r.POST("/app/upgrade", auth, uc.upgradeApp)
}

// Suppress the upstream frontend's Docker-only upgrade message.
func (uc *Usecase) checkVersion(_ *gin.Context, _ *struct{}) (checkVersionOutput, error) {
	return checkVersionOutput{CurrentVersion: uc.Conf.BuildVersion}, nil
}

func (uc *Usecase) desktopUpdateAdmin(c *gin.Context) bool {
	username, _ := uc.Conf.Credentials()
	return username != "" && c.Request.Header.Get("Authorization") != "" &&
		(c.GetString("username") == username || (c.GetString("auth_type") == "api_secret" && c.GetBool("is_admin")))
}

func (uc *Usecase) checkDesktopVersion(c *gin.Context) {
	if !uc.desktopUpdateAdmin(c) {
		web.Fail(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("仅管理员可以升级桌面端"))
		return
	}
	if uc.Conf.DesktopCheckUpdate == nil {
		web.Fail(c, reason.ErrServiceUnavailable.WithHTTPStatus(http.StatusServiceUnavailable).WithMsg("桌面升级服务尚未启动"))
		return
	}
	version, description, err := uc.Conf.DesktopCheckUpdate(c.Request.Context())
	if err != nil {
		web.Fail(c, reason.ErrServer.WithHTTPStatus(http.StatusBadGateway).WithMsg(err.Error()))
		return
	}
	c.JSON(http.StatusOK, checkVersionOutput{HasNewVersion: version != "", CurrentVersion: uc.Conf.BuildVersion, NewVersion: version, Description: description})
}

func (uc *Usecase) upgradeApp(c *gin.Context) {
	if !uc.desktopUpdateAdmin(c) {
		web.Fail(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("仅管理员可以升级桌面端"))
		return
	}
	if uc.Conf.DesktopPrepareUpdate == nil {
		web.Fail(c, reason.ErrServiceUnavailable.WithHTTPStatus(http.StatusServiceUnavailable).WithMsg("桌面升级服务尚未启动"))
		return
	}
	var in struct {
		Version string `json:"version"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil || in.Version == "" || decoder.Decode(new(any)) != io.EOF {
		web.Fail(c, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg("请确认要升级的版本"))
		return
	}
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		web.Fail(c, reason.ErrServer.WithHTTPStatus(http.StatusInternalServerError).WithMsg("不支持 SSE"))
		return
	}
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(12 * time.Minute))
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	sendEvent := func(event string, data any) {
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, encoded)
		flusher.Flush()
	}
	sendEvent("start", gin.H{"msg": "开始下载桌面升级包"})
	restart, err := uc.Conf.DesktopPrepareUpdate(c.Request.Context(), in.Version, func(current, total int64) {
		percent := 0
		if total > 0 {
			percent = int(current * 100 / total)
		}
		sendEvent("progress", gin.H{"current": current, "total": total, "percent": percent})
	})
	if err != nil {
		sendEvent("error", gin.H{"msg": err.Error()})
		return
	}
	sendEvent("complete", gin.H{"msg": "升级包已校验，桌面端将自动重启"})
	restart()
}
