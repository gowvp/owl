//go:build desktop

package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/conf"
	"github.com/ixugo/goddd/pkg/web"
)

func TestDesktopUpgradeAdminOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bc := conf.DefaultConfig()
	bc.Server.Username, bc.Server.Password = "administrator", "configured"
	bc.BuildVersion = "v1.4.22"
	prepared, restarted := 0, 0
	bc.DesktopCheckUpdate = func(context.Context) (string, string, error) { return "v1.4.23", "test", nil }
	bc.DesktopPrepareUpdate = func(_ context.Context, version string, progress func(int64, int64)) (func(), error) {
		if version != "v1.4.23" {
			t.Fatalf("unexpected version: %s", version)
		}
		prepared++
		progress(100, 100)
		return func() { restarted++ }, nil
	}
	uc := &Usecase{Conf: &bc}
	r := gin.New()
	uc.registerUpgrade(r, AuthMiddleware("test-jwt-secret", "test-api-secret", "", bc.Server.Username))
	authToken := func(user string) string {
		token, err := web.NewToken(web.NewClaimsData().SetUsername(user), "test-jwt-secret", web.WithExpiresAt(time.Now().Add(time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + token
	}
	admin, other := authToken(bc.Server.Username), authToken("other")
	for _, tc := range []struct {
		name, method, path, token, body string
		status                          int
	}{
		{"unauth check", "GET", "/app/desktop/version/check", "", "", 401},
		{"other check", "GET", "/app/desktop/version/check", other, "", 403},
		{"admin check", "GET", "/app/desktop/version/check", admin, "", 200},
		{"unauth", "POST", "/app/upgrade", "", `{"version":"v1.4.23"}`, 401},
		{"other", "POST", "/app/upgrade", other, `{"version":"v1.4.23"}`, 403},
		{"missing version", "POST", "/app/upgrade", admin, `{}`, 400},
		{"arbitrary URL", "POST", "/app/upgrade", admin, `{"version":"v1.4.23","url":"https://example.com"}`, 400},
		{"admin", "POST", "/app/upgrade", admin, `{"version":"v1.4.23"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", tc.token)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("got %d want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.name == "admin" && (!strings.Contains(rec.Body.String(), "event: complete") || !strings.Contains(rec.Body.String(), "event: progress")) {
				t.Fatalf("missing SSE: %s", rec.Body)
			}
		})
	}
	if prepared != 1 || restarted != 1 {
		t.Fatalf("prepare=%d restart=%d", prepared, restarted)
	}
	info, err := uc.checkVersion(nil, nil)
	if err != nil || info.HasNewVersion {
		t.Fatal("legacy Docker updater must not prompt desktop users")
	}
}
