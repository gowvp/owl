package api

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs"
	"github.com/ixugo/goddd/pkg/reason"
)

type extendedPTZInput struct {
	ChannelID string `uri:"id" json:"-" binding:"required"`
	gbs.ExtendedPTZ
}

func (a IPCAPI) gbPTZTarget(c *gin.Context, id string) (*ipc.Device, *ipc.Channel, error) {
	ch, err := a.ipc.GetChannel(c.Request.Context(), id)
	if err != nil {
		return nil, nil, err
	}
	dev, err := a.ipc.GetDevice(c.Request.Context(), ch.DID)
	if err != nil {
		return nil, nil, err
	}
	if dev.GetType() != ipc.TypeGB28181 {
		return nil, nil, reason.ErrBadRequest.WithMsg("此功能仅支持国标通道")
	}
	if !dev.IsOnline {
		return nil, nil, reason.ErrBadRequest.WithMsg("设备离线")
	}
	return dev, ch, nil
}

func (a IPCAPI) extendedPTZ(c *gin.Context, in *extendedPTZInput) (gin.H, error) {
	cmd, err := gbs.BuildExtendedPTZ(in.ExtendedPTZ)
	if err != nil {
		return nil, reason.ErrBadRequest.WithMsg(err.Error())
	}
	dev, ch, err := a.gbPTZTarget(c, in.ChannelID)
	if err != nil {
		return nil, err
	}
	if err = a.uc.SipServer.PTZControl(dev.DeviceID, ch.ChannelID, cmd); err != nil {
		return nil, reason.ErrServer.WithMsg("设备未确认云台指令").With(err.Error())
	}
	return gin.H{"msg": "控制指令已发送"}, nil
}

func (a IPCAPI) queryPresets(c *gin.Context, in *channelIDInput) (gin.H, error) {
	dev, ch, err := a.gbPTZTarget(c, in.ID)
	if err != nil {
		return nil, err
	}
	items, err := a.uc.SipServer.QueryPresets(c.Request.Context(), dev.DeviceID, ch.ChannelID)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, reason.ErrServer.WithMsg("预置位查询超时，请刷新重试")
		}
		return nil, reason.ErrServer.WithMsg("预置位查询失败，请检查设备是否支持").With(err.Error())
	}
	return gin.H{"items": items}, nil
}
