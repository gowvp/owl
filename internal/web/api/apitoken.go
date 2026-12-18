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

// listAPITokensGin 令牌列表（掩码 + scopes + 调用量 + 最后使用）；DB 失败如实报错
func (uc *Usecase) listAPITokensGin(c *gin.Context) {
	if apitokenDB == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "令牌存储不可用"})
		return
	}
	var rows []APIToken
	if err := apitokenDB.Order("id DESC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "查询令牌列表失败: " + err.Error()})
		return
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
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"items": items}, "msg": ""})
}

// createAPITokenGin 创建令牌（scopes 多选，默认 read；明文仅本次返回）
func (uc *Usecase) createAPITokenGin(c *gin.Context) {
	var in struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	_ = c.BindJSON(&in)
	if strings.TrimSpace(in.Name) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "名称必填"})
		return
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
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "rand failed"})
		return
	}
	plain := "owl-" + hex.EncodeToString(buf)
	t := APIToken{
		Name:      in.Name,
		TokenHash: hashAPIToken(plain),
		TokenTail: plain[len(plain)-4:],
		Scopes:    strings.Join(scopes, ","),
	}
	if apitokenDB == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "令牌存储不可用"})
		return
	}
	if err := apitokenDB.Create(&t).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "创建令牌失败: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": t.ID, "name": t.Name, "token": plain, "scopes": scopes}, "msg": ""})
}

// revokeAPITokenGin 作废令牌；ID 不存在或 DB 失败如实报错
func (uc *Usecase) revokeAPITokenGin(c *gin.Context) {
	id := c.Param("id")
	if apitokenDB == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "令牌存储不可用"})
		return
	}
	now := time.Now()
	res := apitokenDB.Model(&APIToken{}).Where("id = ?", id).Update("revoked_at", now)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "作废令牌失败: " + res.Error.Error()})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"code": 404, "msg": "令牌不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": id}, "msg": ""})
}

// deleteAPITokenGin 永久删除令牌行（仅对已作废令牌开放）；ID 不存在/未作废/DB 失败如实报错
func (uc *Usecase) deleteAPITokenGin(c *gin.Context) {
	id := c.Param("id")
	if apitokenDB == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "令牌存储不可用"})
		return
	}
	var t APIToken
	if err := apitokenDB.Where("id = ?", id).First(&t).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"code": 404, "msg": "令牌不存在"})
		return
	}
	if t.RevokedAt == nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "请先作废令牌再删除"})
		return
	}
	if err := apitokenDB.Delete(&APIToken{}, t.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "删除令牌失败: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": id}, "msg": ""})
}
