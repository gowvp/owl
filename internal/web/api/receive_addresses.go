package api

import (
	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/core/sms"
)

func receiveAddresses(c *gin.Context, _ *struct{}) (sms.ReceiveAddresses, error) {
	c.Header("Cache-Control", "no-store")
	return sms.SuggestedReceiveAddresses(c.Request.Context()), nil
}

func (api UserAPI) initialReceiveAddresses(c *gin.Context, in *struct{}) (sms.ReceiveAddresses, error) {
	c.Header("Cache-Control", "no-store")
	if !api.conf.NeedsInit() {
		return sms.ReceiveAddresses{}, alreadyInitialized()
	}
	return receiveAddresses(c, in)
}
