package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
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

type createTokenInput struct {
	Name string `json:"name"`
}
type tokenIDInput struct {
	ID int64 `uri:"id" json:"-" binding:"gt=0"`
}

func tokenStoreError() error {
	return reason.ErrDB.WithHTTPStatus(http.StatusInternalServerError).WithMsg("令牌存储操作失败")
}
func (uc *Usecase) listAPITokens(c *gin.Context, _ *struct{}) (any, error) {
	if uc.DB == nil {
		return nil, tokenStoreError()
	}
	var rows []APIToken
	if err := uc.DB.WithContext(c.Request.Context()).Order("id DESC").Find(&rows).Error; err != nil {
		return nil, tokenStoreError()
	}
	items := make([]gin.H, 0, len(rows))
	for _, t := range rows {
		masked := "****"
		if len(t.Token) > 12 {
			masked = t.Token[:8] + "****" + t.Token[len(t.Token)-4:]
		}
		items = append(items, gin.H{"id": t.ID, "name": t.Name, "token_masked": masked, "call_count": t.CallCount, "last_used_at": t.LastUsedAt, "created_at": t.CreatedAt, "revoked": t.RevokedAt != nil})
	}
	return web.PageOutput[gin.H]{Items: items, Total: int64(len(items))}, nil
}
func (uc *Usecase) createAPIToken(c *gin.Context, in *createTokenInput) (any, error) {
	if uc.DB == nil {
		return nil, tokenStoreError()
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return nil, reason.ErrServer.WithHTTPStatus(http.StatusInternalServerError)
	}
	t := APIToken{Name: in.Name, Token: "owl-" + hex.EncodeToString(buf)}
	if err := uc.DB.WithContext(c.Request.Context()).Create(&t).Error; err != nil {
		return nil, tokenStoreError()
	}
	c.Header("Cache-Control", "no-store")
	return gin.H{"id": t.ID, "name": t.Name, "token": t.Token}, nil
}
func (uc *Usecase) revokeAPIToken(c *gin.Context, in *tokenIDInput) (any, error) {
	if uc.DB == nil {
		return nil, tokenStoreError()
	}
	result := uc.DB.WithContext(c.Request.Context()).Model(&APIToken{}).Where("id = ? AND revoked_at IS NULL", in.ID).Update("revoked_at", time.Now())
	if result.Error != nil {
		return nil, tokenStoreError()
	}
	if result.RowsAffected == 0 {
		return nil, reason.ErrNotFound.WithHTTPStatus(http.StatusNotFound).WithMsg("有效令牌不存在")
	}
	return gin.H{"id": c.Param("id")}, nil
}
func (uc *Usecase) deleteAPIToken(c *gin.Context, in *tokenIDInput) (any, error) {
	if uc.DB == nil {
		return nil, tokenStoreError()
	}
	db := uc.DB.WithContext(c.Request.Context())
	result := db.Where("id = ? AND revoked_at IS NOT NULL", in.ID).Delete(&APIToken{})
	if result.Error != nil {
		return nil, tokenStoreError()
	}
	if result.RowsAffected == 0 {
		var n int64
		if err := db.Model(&APIToken{}).Where("id = ?", in.ID).Count(&n).Error; err != nil {
			return nil, tokenStoreError()
		}
		if n == 0 {
			return nil, reason.ErrNotFound.WithHTTPStatus(http.StatusNotFound)
		}
		return nil, reason.ErrUsedLogic.WithHTTPStatus(http.StatusConflict).WithMsg("请先作废令牌")
	}
	return gin.H{"id": c.Param("id")}, nil
}
