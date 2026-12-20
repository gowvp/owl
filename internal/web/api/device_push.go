package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/devicepush"
	"github.com/gowvp/owl/internal/notify"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
)

const pushPath = "/configs/device-push"
const savedField = "********"

func maskedPush(cfg conf.DevicePush) conf.DevicePush {
	for _, bot := range []*conf.Bot{&cfg.WeCom, &cfg.DingTalk, &cfg.Feishu} {
		if bot.URL != "" {
			bot.URL = savedField
		}
		if bot.Secret != "" {
			bot.Secret = savedField
		}
	}
	return cfg
}

func mergeBot(next, old conf.Bot) conf.Bot {
	next.URL = strings.TrimSpace(next.URL)
	next.Secret = strings.TrimSpace(next.Secret)
	if next.URL == savedField {
		next.URL = old.URL
	}
	if next.Secret == savedField {
		next.Secret = ""
		if next.URL == old.URL {
			next.Secret = old.Secret
		}
	}
	if next.URL == "" {
		next.Secret = ""
	}
	return next
}

func registerDevicePush(r *gin.Engine, bc *conf.Bootstrap, auth gin.HandlerFunc) {
	sender := devicepush.New()
	notify.SetStatusFunc(func(id, name string, online bool) {
		sender.Notify(bc.Snapshot().DevicePush, id, name, online)
	})
	notify.SetRobotFunc(func(kind notify.Kind, msg string) {
		sender.NotifyEvent(bc.Snapshot().DevicePush, kind, msg)
	})
	g := r.Group(pushPath, func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16384)
	}, auth, func(c *gin.Context) {
		username, _ := bc.Credentials()
		if username == "" || c.GetHeader("Authorization") == "" || c.GetString("username") != username {
			web.AbortWithStatusJSON(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("仅管理员可管理设备推送"))
		}
		c.Header("Cache-Control", "no-store")
	})
	g.GET("", func(c *gin.Context) { c.JSON(200, maskedPush(bc.Snapshot().DevicePush)) })
	g.PUT("", func(c *gin.Context) {
		var input conf.DevicePush
		if err := c.ShouldBindJSON(&input); err != nil {
			web.Fail(c, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg("推送配置格式错误"))
			return
		}
		var invalid error
		err := bc.Update(func(next *conf.Bootstrap) error {
			old := next.DevicePush
			input.WeCom = mergeBot(input.WeCom, old.WeCom)
			input.DingTalk = mergeBot(input.DingTalk, old.DingTalk)
			input.Feishu = mergeBot(input.Feishu, old.Feishu)
			// Removing the last destination also disables all switches.
			if old.HasBot() && !input.HasBot() {
				input = conf.DevicePush{}
			}
			invalid = devicepush.Validate(input)
			next.DevicePush = input
			return invalid
		})
		if invalid != nil {
			web.Fail(c, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg(invalid.Error()))
			return
		}
		if err != nil {
			web.Fail(c, reason.ErrServer.WithHTTPStatus(http.StatusInternalServerError).WithMsg("保存配置失败，请检查文件权限"))
			return
		}
		c.JSON(200, maskedPush(input))
	})
	g.POST("/test/:platform", func(c *gin.Context) {
		if err := sender.Test(c.Request.Context(), bc.Snapshot().DevicePush, c.Param("platform")); err != nil {
			web.Fail(c, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg(err.Error()))
			return
		}
		c.JSON(200, gin.H{"msg": "测试消息已发送"})
	})
}
