package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// APIToken 平台 API 访问令牌：独立于登录 JWT，供脚本/集成调用方使用。
// scopes 为操作类别组合（read/write/delete/action，逗号分隔）；空=legacy 全类别兼容。
type APIToken struct {
	ID         int64      `gorm:"primaryKey" json:"id"`
	Name       string     `gorm:"column:name;notNull;default:''" json:"name"`
	Token      string     `gorm:"column:token;notNull;default:''" json:"-"`
	Scopes     string     `gorm:"column:scopes;notNull;default:''" json:"-"`
	CallCount  int64      `gorm:"column:call_count;notNull;default:0" json:"call_count"`
	LastUsedAt *time.Time `gorm:"column:last_used_at" json:"last_used_at"`
	CreatedAt  time.Time  `gorm:"column:created_at;autoCreateTime" json:"created_at"`
	RevokedAt  *time.Time `gorm:"column:revoked_at" json:"revoked_at"`
}

// TableName 表名
func (*APIToken) TableName() string { return "api_tokens" }

var apitokenDB *gorm.DB

// setAPITokenDB 注入数据库句柄并建表（setupRouter 初始化时调用）
func setAPITokenDB(db *gorm.DB) {
	apitokenDB = db
	if apitokenDB != nil {
		apitokenDB.AutoMigrate(new(APIToken))
	}
}

// 操作类别常量
const (
	scopeRead   = "read"
	scopeWrite  = "write"
	scopeDelete = "delete"
	scopeAction = "action"
)

// 请求 method+path → 所需操作类别（ScopeGuard 判档）
var (
	reActionPost = regexp.MustCompile(`^/channels/[^/]+/(play|stop|record_mode)$|^/channels/[^/]+/ptz/|^/channels/[^/]+/snapshot$|^/channels/[^/]+/ai/(enable|disable)$`)
	reReadPost   = regexp.MustCompile(`^/channels/[^/]+/records$|^/devices/[^/]+/catalog$`)
)

// exemptPaths 不做 scope 检查的路径前缀（公开/回调/代理）
var exemptPaths = []string{"/health", "/login", "/init", "/webhook", "/onvif", "/static", "/proxy", "/ws", "/app/metrics"}

// classOf 判定请求所需操作类别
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

// tokenScopeAllowed ScopeGuard：令牌 scopes 是否覆盖请求所需类别；空 scopes=legacy 全放行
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

// lookupAPIToken 鉴权中间件回调：明文匹配且未作废则放行，返回 scopes 并累计调用量
func lookupAPIToken(token string) (string, bool) {
	if apitokenDB == nil || token == "" {
		return "", false
	}
	var t APIToken
	if err := apitokenDB.Where("token = ? AND revoked_at IS NULL", token).First(&t).Error; err != nil {
		return "", false
	}
	now := time.Now()
	apitokenDB.Model(&APIToken{}).Where("id = ?", t.ID).Updates(map[string]any{
		"call_count":   gorm.Expr("call_count + 1"),
		"last_used_at": now,
	})
	return t.Scopes, true
}

// listAPITokensGin 令牌列表（掩码 + scopes + 调用量 + 最后使用）
func (uc *Usecase) listAPITokensGin(c *gin.Context) {
	if apitokenDB == nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"items": []any{}}, "msg": ""})
		return
	}
	var rows []APIToken
	apitokenDB.Order("id DESC").Find(&rows)
	items := make([]gin.H, 0, len(rows))
	for _, t := range rows {
		masked := t.Token
		if len(masked) > 12 {
			masked = masked[:8] + "****" + masked[len(masked)-4:]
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
	allowed := map[string]bool{scopeRead: true, scopeWrite: true, scopeDelete: true, scopeAction: true}
	scopes := make([]string, 0, len(in.Scopes))
	for _, s := range in.Scopes {
		s = strings.TrimSpace(s)
		if allowed[s] {
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		scopes = []string{scopeRead} // 默认最小权限
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "rand failed"})
		return
	}
	t := APIToken{Name: in.Name, Token: "owl-" + hex.EncodeToString(buf), Scopes: strings.Join(scopes, ",")}
	if apitokenDB == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "db unavailable"})
		return
	}
	apitokenDB.Create(&t)
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": t.ID, "name": t.Name, "token": t.Token, "scopes": scopes}, "msg": ""})
}

// revokeAPITokenGin 作废令牌（保留行以留存统计）
func (uc *Usecase) revokeAPITokenGin(c *gin.Context) {
	id := c.Param("id")
	now := time.Now()
	if apitokenDB != nil {
		apitokenDB.Model(&APIToken{}).Where("id = ?", id).Update("revoked_at", now)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": id}, "msg": ""})
}

// deleteAPITokenGin 永久删除令牌行（仅对已作废令牌开放，清理统计）
func (uc *Usecase) deleteAPITokenGin(c *gin.Context) {
	id := c.Param("id")
	if apitokenDB != nil {
		var t APIToken
		if err := apitokenDB.Where("id = ?", id).First(&t).Error; err == nil && t.RevokedAt != nil {
			apitokenDB.Where("id = ?", id).Delete(&APIToken{})
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": id}, "msg": ""})
}
