package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newTokenTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(new(APIToken)); err != nil {
		t.Fatal(err)
	}
	return db
}

// #78: create/revoke/delete report DB failures and invalid ops; list failure must not look empty
func TestAPITokenErrorReporting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTokenTestDB(t)
	setAPITokenDB(db)
	uc := &Usecase{}

	req := func(method, url, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.POST("/api_tokens", uc.createAPITokenGin)
		r.POST("/api_tokens/:id/revoke", uc.revokeAPITokenGin)
		r.DELETE("/api_tokens/:id", uc.deleteAPITokenGin)
		r.GET("/api_tokens", uc.listAPITokensGin)
		w := httptest.NewRecorder()
		httpReq := httptest.NewRequest(method, url, strings.NewReader(body))
		httpReq.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, httpReq)
		return w
	}

	// empty name -> code400
	w := req(http.MethodPost, "/api_tokens", `{"name":""}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatalf("empty name should return 400: %d %s", w.Code, w.Body.String())
	}
	// create ok
	w = req(http.MethodPost, "/api_tokens", `{"name":"t1","scopes":["read"]}`)
	if !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("create failed: %s", w.Body.String())
	}
	var resp struct {
		Data struct {
			ID    int64  `json:"id"`
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Token == "" {
		t.Fatal("create should return plaintext once")
	}
	// storage keeps digest not plaintext
	var row APIToken
	if err := db.First(&row, resp.Data.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.TokenHash != hashAPIToken(resp.Data.Token) || row.TokenHash == resp.Data.Token {
		t.Fatalf("should store digest only, got hash=%q", row.TokenHash)
	}
	// revoke nonexistent -> 404
	w = req(http.MethodPost, "/api_tokens/999999/revoke", "")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":404`) {
		t.Fatalf("revoke nonexistent should be 404: %d %s", w.Code, w.Body.String())
	}
	// delete non-revoked -> explicit error
	w = req(http.MethodDelete, "/api_tokens/1", "")
	if !strings.Contains(w.Body.String(), "\u5148\u4f5c\u5e9f") {
		t.Fatalf("delete non-revoked should error: %s", w.Body.String())
	}
	// revoke then delete succeeds
	w = req(http.MethodPost, "/api_tokens/1/revoke", "")
	if !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("revoke failed: %s", w.Body.String())
	}
	w = req(http.MethodDelete, "/api_tokens/1", "")
	if !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("delete revoked failed: %s", w.Body.String())
	}
	// DB closed -> list must report error, not empty list
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	w = req(http.MethodGet, "/api_tokens", "")
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "\u67e5\u8be2\u4ee4\u724c\u5217\u8868\u5931\u8d25") {
		t.Fatalf("list failure must report error not empty: code=%d body=%s", w.Code, w.Body.String())
	}
}

// #79: integration token only via Authorization header, scopes enforced, not admin for token management
func TestAPITokenAuthBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTokenTestDB(t)
	setAPITokenDB(db)

	plain := "owl-test-token-abcdef0123456789"
	db.Create(&APIToken{Name: "it", TokenHash: hashAPIToken(plain), TokenTail: "6789", Scopes: "read"})

	r := gin.New()
	auth := AuthMiddleware("jwt-secret", "", "", "admin")
	r.GET("/data", auth, func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "auth_type": c.GetString("auth_type"), "is_admin": c.GetBool("is_admin")})
	})
	r.GET("/manage", auth, func(c *gin.Context) {
		if c.GetString("auth_type") == "api_token" {
			c.JSON(http.StatusForbidden, gin.H{"msg": "token management is admin-only"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 1) header -> 200, is_admin=false
	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"is_admin":false`) || !strings.Contains(w.Body.String(), `"auth_type":"api_token"`) {
		t.Fatalf("header-carry should pass and be non-admin: %d %s", w.Code, w.Body.String())
	}
	// 2) ?token= query -> 401 (integration tokens only via Authorization header)
	req = httptest.NewRequest(http.MethodGet, "/data?token="+plain, nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("integration token must not accept ?token=: %d %s", w.Code, w.Body.String())
	}
	// 3) cannot access token management
	req = httptest.NewRequest(http.MethodGet, "/manage", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("integration token must not manage tokens: %d %s", w.Code, w.Body.String())
	}
	// 4) revoked -> 401
	db.Model(&APIToken{}).Where("token_hash = ?", hashAPIToken(plain)).Update("revoked_at", "2026-01-01 00:00:00")
	req = httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token must be rejected: %d", w.Code)
	}
}

// #78/#79: legacy plaintext token migration keeps old tokens working without storing plaintext
func TestAPITokenLegacyMigration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE api_tokens (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL DEFAULT '', token TEXT NOT NULL DEFAULT '', scopes TEXT NOT NULL DEFAULT '', call_count INTEGER NOT NULL DEFAULT 0, last_used_at DATETIME, created_at DATETIME, revoked_at DATETIME)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO api_tokens (name, token) VALUES ('legacy', 'owl-legacy-plain')").Error; err != nil {
		t.Fatal(err)
	}
	setAPITokenDB(db)
	var row APIToken
	if err := db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.TokenHash != hashAPIToken("owl-legacy-plain") {
		t.Fatalf("legacy plaintext should be hashed: %q", row.TokenHash)
	}
	if row.TokenTail != "lain" {
		t.Fatalf("tail wrong: %q", row.TokenTail)
	}
	var plain string
	db.Raw("SELECT token FROM api_tokens WHERE id = ?", row.ID).Scan(&plain)
	if plain != "" {
		t.Fatalf("plaintext must be cleared after migration: %q", plain)
	}
	if _, ok := lookupAPIToken("owl-legacy-plain"); !ok {
		t.Fatal("legacy token should still authenticate after migration")
	}
	if err := setAPITokenDB(db); err != nil {
		t.Fatalf("migration should report success: %v", err)
	}
}

// 迁移失败不得静默：数据库不可用时 setAPITokenDB 必须返回错误（并记录日志）。
func TestAPITokenMigrationFailureIsReported(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE api_tokens (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL DEFAULT '', token TEXT NOT NULL DEFAULT '', scopes TEXT NOT NULL DEFAULT '', call_count INTEGER NOT NULL DEFAULT 0, last_used_at DATETIME, created_at DATETIME, revoked_at DATETIME)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO api_tokens (name, token) VALUES ('legacy', 'owl-legacy-plain')").Error; err != nil {
		t.Fatal(err)
	}
	// 令牌表被删掉模拟迁移/建表失败
	if err := db.Migrator().DropTable("api_tokens"); err != nil {
		t.Fatal(err)
	}
	// 重新创建空表但关闭连接导致查询失败
	sqlDB, _ := db.DB()
	sqlDB.Close()
	if err := setAPITokenDB(db); err == nil {
		t.Fatal("setAPITokenDB must report migration/read failure instead of silently continuing")
	}
	setAPITokenDB(nil)
}
