//go:build !desktop

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestServerBuildDoesNotRegisterDesktopUpgrade(t *testing.T) {
	r := gin.New()
	uc := &Usecase{}
	uc.registerUpgrade(r, func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) })
	for _, path := range []string{"/app/desktop/version/check", "/__owl_desktop/update.js"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status %d", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("POST", "/app/upgrade", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("server OTA route missing: %d", rec.Code)
	}
}
