package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/ixugo/goddd/pkg/web"
	"gorm.io/gorm"
)

func newTokenTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(new(APIToken)); err != nil {
		t.Fatal(err)
	}
	return db
}

// #78: 令牌管理如实报错（裸实体/HTTP 状态，无 code/data 信封）
func TestAPITokenErrorReporting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTokenTestDB(t)
	if err := setAPITokenDB(db); err != nil {
		t.Fatal(err)
	}
	uc := &Usecase{DB: db}

	req := func(method, url, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.POST("/api_tokens", web.WrapH(uc.createAPIToken))
		r.POST("/api_tokens/:id/revoke", web.WrapH(uc.revokeAPIToken))
		r.DELETE("/api_tokens/:id", web.WrapH(uc.deleteAPIToken))
		r.GET("/api_tokens", web.WrapH(uc.listAPITokens))
		w := httptest.NewRecorder()
		httpReq := httptest.NewRequest(method, url, strings.NewReader(body))
		httpReq.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, httpReq)
		return w
	}

	// 空名称 -> HTTP 400，且带 reason/msg
	w := req(http.MethodPost, "/api_tokens", `{"name":""}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "名称") {
		t.Fatalf("empty name should return 400: %d %s", w.Code, w.Body.String())
	}
	// 创建成功：直接返回实体 id/name/token
	w = req(http.MethodPost, "/api_tokens", `{"name":"t1","scopes":["read"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create failed: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID    int64  `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Token == "" {
		t.Fatal("create should return plaintext once")
	}
	// 库中只存摘要不存明文
	var row APIToken
	if err := db.First(&row, created.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.TokenHash != hashAPIToken(created.Token) || row.TokenHash == created.Token {
		t.Fatalf("should store digest only, got hash=%q", row.TokenHash)
	}
	// 列表：裸 items/total，旁边有 scopes
	w = req(http.MethodGet, "/api_tokens", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items"`) || !strings.Contains(w.Body.String(), `"read"`) {
		t.Fatalf("list should return items with scopes: %d %s", w.Code, w.Body.String())
	}
	// 作废不存在 -> 404
	w = req(http.MethodPost, "/api_tokens/999999/revoke", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("revoke nonexistent should be 404: %d %s", w.Code, w.Body.String())
	}
	// 删除未作废 -> 409 先作废
	w = req(http.MethodDelete, "/api_tokens/1", "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "先作废") {
		t.Fatalf("delete non-revoked should 409: %d %s", w.Code, w.Body.String())
	}
	// 作废后删除成功
	w = req(http.MethodPost, "/api_tokens/1/revoke", "")
	if w.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d %s", w.Code, w.Body.String())
	}
	w = req(http.MethodDelete, "/api_tokens/1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete revoked failed: %d %s", w.Code, w.Body.String())
	}
	// DB 关闭 -> 列表 500，不返回空列表
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	w = req(http.MethodGet, "/api_tokens", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("list failure must 500 not empty: code=%d body=%s", w.Code, w.Body.String())
	}
}

// #79: 集成令牌只接受 Authorization 请求头；scope 校验；非管理员
func TestAPITokenAuthBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTokenTestDB(t)
	if err := setAPITokenDB(db); err != nil {
		t.Fatal(err)
	}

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

	// 1) 请求头 -> 200，且非管理员
	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"is_admin":false`) || !strings.Contains(w.Body.String(), `"auth_type":"api_token"`) {
		t.Fatalf("header-carry should pass and be non-admin: %d %s", w.Code, w.Body.String())
	}
	// 2) 查询参数 -> 401
	req = httptest.NewRequest(http.MethodGet, "/data?token="+plain, nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("integration token must not accept ?token=: %d %s", w.Code, w.Body.String())
	}
	// 3) 不可管理令牌
	req = httptest.NewRequest(http.MethodGet, "/manage", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("integration token must not manage tokens: %d %s", w.Code, w.Body.String())
	}
	// 3b) scope 不足 -> 403，且错误体遵循 reason/msg（无 code/data 信封）
	req = httptest.NewRequest(http.MethodPost, "/write", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+plain)
	w = httptest.NewRecorder()
	r.POST("/write", auth, func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), `"code"`) || !strings.Contains(w.Body.String(), "reason") {
		t.Fatalf("insufficient scope should be 403 with reason/msg: %d %s", w.Code, w.Body.String())
	}
	// 4) 已作废 -> 401
	db.Model(&APIToken{}).Where("token_hash = ?", hashAPIToken(plain)).Update("revoked_at", "2026-01-01 00:00:00")
	req = httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token must be rejected: %d", w.Code)
	}
}

// #78/#79: 旧明文令牌迁移后仍可用且库中不保留明文
func TestAPITokenLegacyMigration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Exec("CREATE TABLE api_tokens (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL DEFAULT '', token TEXT NOT NULL DEFAULT '', scopes TEXT NOT NULL DEFAULT '', call_count INTEGER NOT NULL DEFAULT 0, last_used_at DATETIME, created_at DATETIME, revoked_at DATETIME)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO api_tokens (name, token) VALUES ('legacy', 'owl-legacy-plain')").Error; err != nil {
		t.Fatal(err)
	}
	if err := setAPITokenDB(db); err != nil {
		t.Fatalf("migration should report success: %v", err)
	}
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
	if err := db.Migrator().DropTable("api_tokens"); err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.Close()
	if err := setAPITokenDB(db); err == nil {
		t.Fatal("setAPITokenDB must report migration/read failure instead of silently continuing")
	}
	setAPITokenDB(nil)
}
