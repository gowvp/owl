package api

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/notify"
)

func TestDevicePushSettings(t *testing.T) {
	bc := conf.DefaultConfig()
	bc.ConfigPath = filepath.Join(t.TempDir(), "config.toml")
	bc.Server.Username = "owner"
	r := gin.New()
	registerDevicePush(r, &bc, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	defer notify.SetStatusFunc(nil)
	defer notify.SetRobotFunc(nil)
	request := func(user, method, body string, want int) string {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, pushPath, strings.NewReader(body))
		req.Header.Set("Authorization", user)
		r.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "hidden") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	request("user", "GET", "", 403)
	request("user", "PUT", "{}", 403)
	request("owner", "PUT", `{"online":true,"gb_alarm":true,"ai_alarm":true,"system_warning":true,"dingtalk":{"url":"https://oapi.dingtalk.com/robot/send?access_token=hidden","secret":"hidden"}}`, 200)
	masked := request("owner", "GET", "", 200)
	request("owner", "PUT", strings.Replace(masked, `"offline":false`, `"offline":true`, 1), 200)
	request("owner", "PUT", `{"wecom":{"url":"http://localhost"}}`, 400)
	var saved conf.Bootstrap
	if err := conf.SetupConfig(&saved, bc.ConfigPath); err != nil {
		t.Fatal(err)
	}
	cfg := saved.DevicePush
	if cfg != bc.Snapshot().DevicePush || !cfg.Offline || !cfg.Online || !cfg.GBAlarm || !cfg.AIAlarm || !cfg.SystemWarning || cfg.DingTalk.Secret != "hidden" || !strings.Contains(cfg.DingTalk.URL, "hidden") {
		t.Fatal("configuration not preserved")
	}
	request("owner", "PUT", `{"online":true,"offline":true,"dingtalk":{"url":"","secret":"********"}}`, 200)
	if bc.Snapshot().DevicePush != (conf.DevicePush{}) {
		t.Fatal("bot not removed")
	}
}
