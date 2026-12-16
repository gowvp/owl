package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// APIToken 平台 API 访问令牌：独立于登录 JWT，供脚本/集成调用方使用。
// 创建时返回明文一次；列表仅返回掩码；作废保留行以留存调用量统计。
type APIToken struct {
	ID         int64      `gorm:"primaryKey" json:"id"`
	Name       string     `gorm:"column:name;notNull;default:''" json:"name"`
	Token      string     `gorm:"column:token;notNull;default:''" json:"-"`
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

// lookupAPIToken 鉴权中间件回调：明文匹配且未作废则放行，并累计调用量/刷新最后使用
func lookupAPIToken(token string) bool {
	if apitokenDB == nil || token == "" {
		return false
	}
	var t APIToken
	if err := apitokenDB.Where("token = ? AND revoked_at IS NULL", token).First(&t).Error; err != nil {
		return false
	}
	now := time.Now()
	apitokenDB.Model(&APIToken{}).Where("id = ?", t.ID).Updates(map[string]any{
		"call_count":   gorm.Expr("call_count + 1"),
		"last_used_at": now,
	})
	return true
}

// listAPITokensGin 令牌列表（掩码 + 调用量 + 最后使用）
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
		items = append(items, gin.H{
			"id": t.ID, "name": t.Name, "token_masked": masked,
			"call_count": t.CallCount, "last_used_at": t.LastUsedAt,
			"created_at": t.CreatedAt, "revoked": t.RevokedAt != nil,
		})
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"items": items}, "msg": ""})
}

// createAPITokenGin 创建令牌（明文仅本次返回）
func (uc *Usecase) createAPITokenGin(c *gin.Context) {
	var in struct {
		Name string `json:"name"`
	}
	_ = c.BindJSON(&in)
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "rand failed"})
		return
	}
	t := APIToken{Name: in.Name, Token: "owl-" + hex.EncodeToString(buf)}
	if apitokenDB == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "db unavailable"})
		return
	}
	apitokenDB.Create(&t)
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": t.ID, "name": t.Name, "token": t.Token}, "msg": ""})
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
