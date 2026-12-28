package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/core/apitoken"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokencache"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokendb"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
	"gorm.io/gorm"
)

func NewAPITokenCore(db *gorm.DB, host sms.EngineHost) (apitoken.Core, func(), error) {
	repo, err := apitokendb.NewDB(db)
	if err != nil {
		return apitoken.Core{}, nil, err
	}
	cache := apitokencache.NewCache(repo)
	return apitoken.NewCore(cache), cache.Start(host.Context, apitokencache.FlushInterval), nil
}

type tokenIDInput struct {
	ID int64 `uri:"id" json:"-" binding:"gt=0"`
}

func tokenError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, apitoken.ErrNotFound):
		return reason.ErrNotFound.WithHTTPStatus(http.StatusNotFound).WithMsg(err.Error())
	case errors.Is(err, apitoken.ErrMustRevoke):
		return reason.ErrUsedLogic.WithHTTPStatus(http.StatusConflict).WithMsg(err.Error())
	case errors.Is(err, apitoken.ErrExpiry), errors.Is(err, apitoken.ErrIP):
		return reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg(err.Error())
	default:
		return reason.ErrDB.WithHTTPStatus(http.StatusInternalServerError).WithMsg("令牌存储操作失败")
	}
}
func (uc *Usecase) listAPITokens(c *gin.Context, _ *struct{}) (web.PageOutput[apitoken.Item], error) {
	rows, err := uc.APITokenCore.List(c.Request.Context())
	return web.PageOutput[apitoken.Item]{Items: rows, Total: int64(len(rows))}, tokenError(err)
}
func (uc *Usecase) createAPIToken(c *gin.Context, in *apitoken.CreateInput) (apitoken.Created, error) {
	c.Header("Cache-Control", "no-store")
	out, err := uc.APITokenCore.Create(c.Request.Context(), in)
	return out, tokenError(err)
}
func (uc *Usecase) revokeAPIToken(c *gin.Context, in *tokenIDInput) (gin.H, error) {
	err := uc.APITokenCore.Revoke(c.Request.Context(), in.ID)
	return gin.H{"id": strconv.FormatInt(in.ID, 10)}, tokenError(err)
}
func (uc *Usecase) deleteAPIToken(c *gin.Context, in *tokenIDInput) (gin.H, error) {
	err := uc.APITokenCore.Delete(c.Request.Context(), in.ID)
	return gin.H{"id": strconv.FormatInt(in.ID, 10)}, tokenError(err)
}
