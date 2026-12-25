package gbs

import (
	"log/slog"
	"net"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
	"github.com/ixugo/goddd/pkg/orm"

	wsnotify "github.com/gowvp/owl/internal/notify"
)

// MessageNotify 心跳包 XML 结构
type MessageNotify struct {
	CmdType  string `xml:"CmdType"`
	SN       int    `xml:"SN"`
	DeviceID string `xml:"DeviceID"`
}

// keepaliveSourceMismatch 判断心跳来源是否与当前注册目标地址不同。
// 同一设备编号可能被多个进程（例如内置与独立模拟器同时运行）复用；
// 若允许心跳直接切换目标地址，平台 INVITE/BYE 会随心跳在两个进程间来回漂移。
func keepaliveSourceMismatch(registered, incoming net.Addr) bool {
	if registered == nil || incoming == nil {
		return false
	}
	return registered.String() != incoming.String()
}

func (g *GB28181API) sipMessageKeepalive(ctx *sip.Context) {
	var msg MessageNotify
	if err := sip.XMLDecode(ctx.Request.Body(), &msg); err != nil {
		ctx.Log.Error("Message Unmarshal xml err", "err", err)
		return
	}

	// 程序重启后内存丢失，收到 keepalive 时补上
	existing, alreadyLoaded := g.svr.memoryStorer.Load(ctx.DeviceID)
	if !alreadyLoaded {
		g.svr.memoryStorer.LoadOrStore(ctx.DeviceID, &Device{
			conn:   ctx.Request.GetConnection(),
			source: ctx.Source,
			to:     ctx.To,
			region: ctx.To.URI.Host(),
		})
	} else {
		existing.registerWithKeepaliveMutex.Lock()
		defer existing.registerWithKeepaliveMutex.Unlock()
		if keepaliveSourceMismatch(existing.source, ctx.Source) {
			// 保留原注册地址作为信令目标，避免同编号设备交替劫持 INVITE；
			// 仅刷新心跳与在线状态，地址切换需等待设备重新 REGISTER。
			if err := g.svr.memoryStorer.Change(ctx.DeviceID, func(d *ipc.Device) error {
				d.KeepaliveAt = orm.Now()
				d.IsOnline = true
				return nil
			}, func(d *Device) {}); err != nil {
				if orm.IsErrRecordNotFound(err) {
					g.svr.memoryStorer.DeleteDevice(ctx.DeviceID)
					ctx.Log.Warn("keepalive 拒绝: 设备未注册，需先 REGISTER")
					wsnotify.IPCWarn("心跳被拒: 设备未注册", ctx.DeviceID, "")
					ctx.String(401, "Unauthorized - device need registered")
					return
				}
				ctx.Log.Error("keepalive", "err", err)
				return
			}
			slog.Warn("忽略设备心跳来源地址切换，请确认未同时运行使用相同设备编号的模拟器或设备",
				"device_id", ctx.DeviceID,
				"registered_source", existing.source.String(),
				"keepalive_source", ctx.Source.String(),
			)
			wsnotify.IPCWarn("检测到相同设备编号从另一地址心跳，已忽略地址切换；请停止其中一个模拟器或重新注册", ctx.DeviceID, "")
			ctx.String(200, "OK")
			return
		}
	}

	if err := g.svr.memoryStorer.Change(ctx.DeviceID, func(d *ipc.Device) error {
		d.KeepaliveAt = orm.Now()
		d.IsOnline = true // 收到心跳即视为在线，不依赖 Status 字段值
		d.Address = ctx.Source.String()
		d.Transport = ctx.Source.Network()
		return nil
	}, func(d *Device) {
		d.conn = ctx.Request.GetConnection()
		d.source = ctx.Source
		d.to = ctx.To
		d.region = ctx.To.URI.Host()
	}); err != nil {
		if orm.IsErrRecordNotFound(err) {
			g.svr.memoryStorer.DeleteDevice(ctx.DeviceID)
			ctx.Log.Warn("keepalive 拒绝: 设备未注册，需先 REGISTER")
			wsnotify.IPCWarn("心跳被拒: 设备未注册", ctx.DeviceID, "")
			ctx.String(401, "Unauthorized - device need registered")
			return
		}
		ctx.Log.Error("keepalive", "err", err)
		return
	}

	// 必须在 Change(IsOnline=true) 之后触发，QueryCatalog 会检查 IsOnline
	if !alreadyLoaded {
		slog.Info("keepalive 触发 Catalog 补载", "device_id", ctx.DeviceID)
		_ = g.QueryCatalog(ctx.DeviceID)
	}

	ctx.String(200, "OK")
}
