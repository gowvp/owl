package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/core/bz"
	"github.com/gowvp/owl/pkg/gbs"
	"github.com/ixugo/goddd/pkg/reason"
)

type playbackControlInput struct {
	ID string `uri:"id" binding:"required"`
	gbs.PlaybackControlInput
}

func (a IPCAPI) controlPlayback(c *gin.Context, in *playbackControlInput) (gbs.PlaybackControlState, error) {
	if !bz.IsGB28181(in.ID) {
		return gbs.PlaybackControlState{}, reason.ErrUsedLogic.WithMsg("仅支持 GB28181 回放")
	}
	ch, err := a.ipc.GetChannel(c.Request.Context(), in.ID)
	if err != nil {
		return gbs.PlaybackControlState{}, err
	}
	out, err := a.uc.SipServer.ControlPlayback(c.Request.Context(), ch, in.PlaybackControlInput)
	if err != nil {
		if sipErr, ok := errors.AsType[*gbs.PlaybackSIPError](err); ok {
			code := http.StatusBadGateway
			if sipErr.Status == http.StatusForbidden || sipErr.Status == http.StatusNotImplemented {
				code = sipErr.Status
			}
			return out, reason.ErrUsedLogic.WithMsg(err.Error()).SetHTTPStatus(code)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return out, reason.ErrTimeout.WithMsg(err.Error()).SetHTTPStatus(http.StatusGatewayTimeout)
		}
		return out, reason.ErrUsedLogic.WithMsg(err.Error())
	}
	return out, nil
}
