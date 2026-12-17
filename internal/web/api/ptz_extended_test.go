package api

import (
	"github.com/gin-gonic/gin"
	"github.com/ixugo/goddd/pkg/web"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtendedPTZBindsChannelAndPresetSeparately(t *testing.T) {
	r := gin.New()
	var got extendedPTZInput
	r.POST("/channels/:id/ptz/advanced", web.WrapH(func(c *gin.Context, in *extendedPTZInput) (gin.H, error) { got = *in; return gin.H{"msg": "ok"}, nil }))
	req := httptest.NewRequest("POST", "/channels/ch123/ptz/advanced", strings.NewReader(`{"action":"preset","operation":"goto","id":7,"ChannelID":"evil"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 || got.ChannelID != "ch123" || got.ExtendedPTZ.ID != 7 {
		t.Fatalf("%d %+v %s", w.Code, got, w.Body.String())
	}
}

func TestExtendedPTZRejectsMissingCruisePoint(t *testing.T) {
	r := gin.New()
	r.POST("/channels/:id/ptz/advanced", web.WrapH(IPCAPI{}.extendedPTZ))
	req := httptest.NewRequest("POST", "/channels/ch123/ptz/advanced", strings.NewReader(`{"action":"cruise","operation":"remove","id":1}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "无效云台参数") {
		t.Fatalf("invalid response: %d %s", w.Code, w.Body.String())
	}
}
