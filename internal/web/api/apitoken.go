package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
	"gorm.io/gorm"
)

// APIToken 平台 API 访问令牌：独立于登录 JWT，供脚本/集成调用方使用。
// 存储：仅保存令牌的不可逆 SHA-256 摘要（TokenHash），不保存可直接使用的明文；
// 明文只在创建响应返回一次。scopes 为操作类别组合（read/write/delete/action）。
type APIToken struct {
	ID         int64      `gorm:"primaryKey" json:"id"`
	Name       string     `gorm:"column:name;notNull;default:''" json:"name"`
	TokenHash  string     `gorm:"column:token_hash;index;notNull;default:''" json:"-"`
	TokenTail  string     `gorm:"column:token_tail;notNull;default:''" json:"-"`
	Scopes     string     `gorm:"column:scopes;notNull;default:''" json:"-"`
	CallCount  int64      `gorm:"column:call_count;notNull;default:0" json:"call_count"`
	LastUsedAt *time.Time `gorm:"column:last_used_at" json:"last_used_at"`
	CreatedAt  time.Time  `gorm:"column:created_at;autoCreateTime" json:"created_at"`
	RevokedAt  *time.Time `gorm:"column:revoked_at" json:"revoked_at"`
}

// TableName 表名
func (*APIToken) TableName() string { return "api_tokens" }

var apitokenDB *gorm.DB

// setAPITokenDB 注入令牌库并执行建表/旧明文迁移。
// 迁移失败必须显式返回错误并写错误日志（调用方记录），不得静默继续：
// 旧版本的明文令牌若没回填摘要，客户端会直接 401，运维需要日志线索和明确的修复指引。
func setAPITokenDB(db *gorm.DB) error {
	apitokenDB = db
	if apitokenDB == nil {
		return nil
	}
	if err := apitokenDB.AutoMigrate(new(APIToken)); err != nil {
		slog.Error("API Token 表迁移失败：令牌管理与鉴权不可用，请检查数据库", "err", err)
		return fmt.Errorf("API Token 表迁移失败: %w", err)
	}
	// #79 迁移：旧版本令牌以明文存于 token 列——回填摘要与尾号后清除明文，
	// 使旧令牌继续可用同时库中不保留可直接使用的凭证。
	if !apitokenDB.Migrator().HasColumn(&APIToken{}, "token") {
		return nil
	}
	var rows []struct {
		ID    int64
		Token string
	}
	if err := apitokenDB.Raw("SELECT id, token FROM api_tokens WHERE token IS NOT NULL AND token <> '' AND (token_hash IS NULL OR token_hash = '')").Scan(&rows).Error; err != nil {
		slog.Error("读取旧版明文 API Token 失败：旧令牌无法回填摘要，升级后这些令牌会鉴权失败；"+
			"请修复数据库连接后重启，或在令牌管理页为旧客户端重新创建令牌（请客户端改用 Authorization: Bearer <新令牌>）", "err", err)
		return fmt.Errorf("读取旧版 API Token 失败: %w", err)
	}
	failed := 0
	for _, r := range rows {
		hash := hashAPIToken(r.Token)
		tail := r.Token
		if len(tail) > 4 {
			tail = tail[len(tail)-4:]
		}
		if err := apitokenDB.Exec("UPDATE api_tokens SET token_hash = ?, token_tail = ?, token = '' WHERE id = ?", hash, tail, r.ID).Error; err != nil {
			failed++
			slog.Error("旧版明文 API Token 迁移失败（该令牌升级后将鉴权失败）",
				"id", r.ID, "tail", tail, "err", err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("有 %d 条旧版 API Token 迁移失败，请检查数据库后重启；旧客户端需重新创建令牌", failed)
	}
	if len(rows) > 0 {
		slog.Info("已迁移旧版明文 API Token", "count", len(rows))
	}
	return nil
}

const (
	scopeRead   = "read"
	scopeWrite  = "write"
	scopeDelete = "delete"
	scopeAction = "action"
)

var (
	reActionPost = regexp.MustCompile(`^/channels/[^/]+/(play|stop|record_mode)$|^/channels/[^/]+/ptz/|^/channels/[^/]+/snapshot$|^/channels/[^/]+/ai/(enable|disable)$`)
	reReadPost   = regexp.MustCompile(`^/channels/[^/]+/records$|^/devices/[^/]+/catalog$`)
)

var exemptPaths = []string{"/health", "/login", "/init", "/webhook", "/onvif", "/static", "/proxy", "/ws", "/app/metrics"}

func classOf(method, path string) string {
	if method == "GET" {
		return scopeRead
	}
	if method == "DELETE" {
		return scopeDelete
	}
	if reActionPost.MatchString(path) {
		return scopeAction
	}
	if reReadPost.MatchString(path) {
		return scopeRead
	}
	return scopeWrite
}

func tokenScopeAllowed(c *gin.Context, scopes string) bool {
	path := c.Request.URL.Path
	for _, p := range exemptPaths {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	if scopes == "" {
		return true // legacy 令牌兼容
	}
	need := classOf(c.Request.Method, path)
	for _, s := range strings.Split(scopes, ",") {
		if strings.TrimSpace(s) == need {
			return true
		}
	}
	return false
}

// hashAPIToken 令牌不可逆摘要（SHA-256），存储与查找只使用摘要
func hashAPIToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// lookupAPIToken 鉴权中间件回调：按摘要匹配且未作废则放行，返回 scopes 并累计调用量
func lookupAPIToken(token string) (string, bool) {
	if apitokenDB == nil || token == "" {
		return "", false
	}
	var t APIToken
	if err := apitokenDB.Where("token_hash = ? AND revoked_at IS NULL", hashAPIToken(token)).First(&t).Error; err != nil {
		return "", false
	}
	now := time.Now()
	apitokenDB.Model(&APIToken{}).Where("id = ?", t.ID).Updates(map[string]any{
		"call_count":   gorm.Expr("call_count + 1"),
		"last_used_at": now,
	})
	return t.Scopes, true
}

type createTokenInput struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
}
type tokenIDInput struct {
	ID int64 `uri:"id" json:"-" binding:"gt=0"`
}

func tokenStoreError() error {
	return reason.ErrDB.WithHTTPStatus(http.StatusInternalServerError).WithMsg("令牌存储操作失败")
}

// tokenDB 取当前令牌库：优先用注入到 Usecase 的 DB（测试/上游约定），
// 回落到包级 apitokenDB（setupRouter 授权中间件查找凭证用的同一句柄）。
func (uc *Usecase) tokenDB() *gorm.DB {
	if uc != nil && uc.DB != nil {
		return uc.DB
	}
	return apitokenDB
}

// listAPITokens 令牌列表（掩码 + scopes + 调用量 + 最后使用）；失败如实报错不返回空列表
func (uc *Usecase) listAPITokens(c *gin.Context, _ *struct{}) (any, error) {
	db := uc.tokenDB()
	if db == nil {
		return nil, tokenStoreError()
	}
	var rows []APIToken
	if err := db.WithContext(c.Request.Context()).Order("id DESC").Find(&rows).Error; err != nil {
		return nil, tokenStoreError()
	}
	items := make([]gin.H, 0, len(rows))
	for _, t := range rows {
		masked := "owl-****" + t.TokenTail
		if len(masked) < 8 {
			masked = "owl-****"
		}
		scopeList := []string{}
		if t.Scopes != "" {
			scopeList = strings.Split(t.Scopes, ",")
		}
		items = append(items, gin.H{
			"id": t.ID, "name": t.Name, "token_masked": masked, "scopes": scopeList,
			"call_count": t.CallCount, "last_used_at": t.LastUsedAt,
			"created_at": t.CreatedAt, "revoked": t.RevokedAt != nil,
		})
	}
	return web.PageOutput[gin.H]{Items: items, Total: int64(len(items))}, nil
}

// createAPIToken 创建令牌（scopes 多选，默认 read；明文仅本次返回，库中只存摘要）
func (uc *Usecase) createAPIToken(c *gin.Context, in *createTokenInput) (any, error) {
	db := uc.tokenDB()
	if db == nil {
		return nil, tokenStoreError()
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg("名称必填")
	}
	allowed := map[string]bool{scopeRead: true, scopeWrite: true, scopeDelete: true, scopeAction: true}
	scopes := make([]string, 0, len(in.Scopes))
	for _, s := range in.Scopes {
		s = strings.TrimSpace(s)
		if allowed[s] {
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		scopes = []string{scopeRead}
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return nil, reason.ErrServer.WithHTTPStatus(http.StatusInternalServerError)
	}
	plain := "owl-" + hex.EncodeToString(buf)
	t := APIToken{
		Name:      name,
		TokenHash: hashAPIToken(plain),
		TokenTail: plain[len(plain)-4:],
		Scopes:    strings.Join(scopes, ","),
	}
	if err := db.WithContext(c.Request.Context()).Create(&t).Error; err != nil {
		return nil, tokenStoreError()
	}
	c.Header("Cache-Control", "no-store")
	return gin.H{"id": t.ID, "name": t.Name, "token": plain, "scopes": scopes}, nil
}

// revokeAPIToken 作废令牌；ID 不存在或 DB 失败如实报错
func (uc *Usecase) revokeAPIToken(c *gin.Context, in *tokenIDInput) (any, error) {
	db := uc.tokenDB()
	if db == nil {
		return nil, tokenStoreError()
	}
	res := db.WithContext(c.Request.Context()).Model(&APIToken{}).Where("id = ? AND revoked_at IS NULL", in.ID).Update("revoked_at", time.Now())
	if res.Error != nil {
		return nil, tokenStoreError()
	}
	if res.RowsAffected == 0 {
		var n int64
		if err := db.WithContext(c.Request.Context()).Model(&APIToken{}).Where("id = ?", in.ID).Count(&n).Error; err != nil {
			return nil, tokenStoreError()
		}
		if n == 0 {
			return nil, reason.ErrNotFound.WithHTTPStatus(http.StatusNotFound).WithMsg("令牌不存在")
		}
		return nil, reason.ErrUsedLogic.WithHTTPStatus(http.StatusConflict).WithMsg("令牌已作废")
	}
	return gin.H{"id": in.ID}, nil
}

// deleteAPIToken 永久删除令牌行（仅对已作废令牌开放）；未作废返回 409 提示先作废，不存在返回 404
func (uc *Usecase) deleteAPIToken(c *gin.Context, in *tokenIDInput) (any, error) {
	db := uc.tokenDB()
	if db == nil {
		return nil, tokenStoreError()
	}
	var t APIToken
	if err := db.WithContext(c.Request.Context()).Where("id = ?", in.ID).First(&t).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, reason.ErrNotFound.WithHTTPStatus(http.StatusNotFound).WithMsg("令牌不存在")
		}
		return nil, tokenStoreError()
	}
	if t.RevokedAt == nil {
		return nil, reason.ErrUsedLogic.WithHTTPStatus(http.StatusConflict).WithMsg("请先作废令牌再删除")
	}
	if err := db.WithContext(c.Request.Context()).Delete(&APIToken{}, t.ID).Error; err != nil {
		return nil, tokenStoreError()
	}
	return gin.H{"id": in.ID}, nil
}
