package api

import (
	"bytes"
	"encoding/json"
	"github.com/gowvp/owl/internal/core/apitoken"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokencache"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokendb"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/ixugo/goddd/pkg/orm"
	"github.com/ixugo/goddd/pkg/web"
	"gorm.io/gorm"
)

func contractRequest(t *testing.T, r http.Handler, method, path, body string, status int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out map[string]any
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	for _, key := range []string{"code", "data"} {
		if _, ok := out[key]; ok {
			t.Fatalf("unexpected %s", key)
		}
	}
	if status >= 400 && (out["reason"] == nil || out["msg"] == nil) {
		t.Fatal(out)
	}
	return out
}

func TestTokenResponses(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	repo, err := apitokendb.NewDB(db)
	if err != nil {
		t.Fatal(err)
	}
	uc := &Usecase{DB: db, APITokenCore: apitoken.NewCore(apitokencache.NewCache(repo))}
	r := gin.New()
	r.GET("/api_tokens", web.WrapH(uc.listAPITokens))
	r.POST("/api_tokens", web.WrapH(uc.createAPIToken))
	r.POST("/api_tokens/:id/revoke", web.WrapH(uc.revokeAPIToken))
	r.DELETE("/api_tokens/:id", web.WrapH(uc.deleteAPIToken))
	contractRequest(t, r, "POST", "/api_tokens", "{", 400)
	contractRequest(t, r, "POST", "/api_tokens", `{"name":"demo"}`, 400)
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	contractRequest(t, r, "POST", "/api_tokens", `{"name":"demo","expires_at":"`+expires+`","ip_whitelist":["bogus"]}`, 400)
	item := contractRequest(t, r, "POST", "/api_tokens", `{"name":"demo","expires_at":"`+expires+`","ip_whitelist":[]}`, 200)
	if item["name"] != "demo" || item["token"] == nil {
		t.Fatal("missing fields")
	}
	list := contractRequest(t, r, "GET", "/api_tokens", "", 200)
	if list["total"] != float64(1) || list["items"].([]any)[0].(map[string]any)["token"] != nil {
		t.Fatal("bad token list")
	}
	contractRequest(t, r, "DELETE", "/api_tokens/1", "", 409)
	contractRequest(t, r, "POST", "/api_tokens/1/revoke", "", 200)
	contractRequest(t, r, "DELETE", "/api_tokens/1", "", 200)
	contractRequest(t, r, "DELETE", "/api_tokens/1", "", 404)
}

func TestTimeRangeCompatibility(t *testing.T) {
	r := gin.New()
	r.POST("/:id", web.WrapH(func(c *gin.Context, in *deviceRangeInput) (any, error) {
		if err := in.validate(); err != nil {
			return nil, err
		}
		if in.ID != "ch" || in.StartAt.Unix() != 1700000000 || in.EndAt.Unix() != 1700000060 {
			t.Fatal(in)
		}
		return gin.H{}, nil
	}))
	for _, body := range []string{
		`{"start_at":1700000000,"end_at":1700000060000}`,
		`{"start":1700000000,"end":1700000060}`,
		`{"start_time":1700000000,"end_time":1700000060}`,
		`{"start_at":"2023-11-14T22:13:20Z","start":1700000000,"end_at":"1700000060"}`,
	} {
		contractRequest(t, r, "POST", "/ch", body, 200)
	}
	for _, body := range []string{`{}`, `{"start_at":1700000000,"end_at":1700000000}`, `{"start_at":1700000000,"start":1700000001,"end":1700000060}`} {
		contractRequest(t, r, "POST", "/ch", body, 400)
	}
	r.GET("/", web.WrapH(func(c *gin.Context, _ *struct{}) (any, error) {
		var a, b orm.Time
		if err := bindRange(c, &a, &b, true); err != nil {
			return nil, err
		}
		if a.UnixMilli() != 1700000000000 || b.UnixMilli() != 1700000060123 {
			t.Fatal(a, b)
		}
		return gin.H{}, nil
	}))
	for _, q := range []string{"start_ms=1700000000000&end_ms=1700000060123", "start_at=1700000000&end_at=1700000060123", "start_at=2023-11-14T22:13:20Z&end_at=1700000060123"} {
		contractRequest(t, r, "GET", "/?"+q, "", 200)
	}
	contractRequest(t, r, "GET", "/?start_ms=1700000000001&start_at=1700000000&end_at=1700000060123", "", 400)
}

func TestSnapshotAuthAndLink(t *testing.T) {
	t.Chdir(t.TempDir())
	r := gin.New()
	registerGB28181(r, IPCAPI{}, AuthMiddleware("jwt", "test-key", "", "admin"))
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatal(err)
	}
	contractRequest(t, r, "POST", "/gb28181/snapshot", b.String(), 401)
	contractRequest(t, r, "POST", "/gb28181/snapshot?token=test-key", "bad", 400)
	if files, _ := os.ReadDir("."); len(files) != 0 {
		t.Fatal("unexpected write")
	}
	contractRequest(t, r, "POST", "/gb28181/snapshot?token=test-key", b.String(), 200)
	if files, _ := os.ReadDir("."); len(files) != 1 {
		t.Fatal("no snapshot")
	}
	token := "Bearer a+b/c&d="
	link := snapshotLink("https://example.org", "ch", token)
	u, err := url.Parse(link)
	if err != nil || strings.Contains(link, " ") || u.Query().Get("token") != token {
		t.Fatal(link)
	}
}
