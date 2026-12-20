package sms

import "github.com/gowvp/owl/internal/conf"

// PlaybackMedia 让代理跟随当前引擎的媒体端口，保留原始配置供下次切换。
func (n *NodeManager) PlaybackMedia(cfg conf.Media) conf.Media {
	if n != nil {
		if live := n.current.Load(); live != nil {
			cfg.IP, cfg.HTTPPort, cfg.Type = live.IP, live.Ports.HTTP, live.Type
		}
	}
	return cfg
}

// runtimeMediaServer 在副本上叠加运行时地址和端口，保留数据库中的其他业务字段。
// Bootstrap is the source of truth for the default node (also at startup).
// Reading a committed snapshot avoids stale DB/cache copies and a second write
// transaction during initialization. Other media nodes retain their own values.
func (n *NodeManager) runtimeMediaServer(server *MediaServer) *MediaServer {
	if server == nil || n == nil || n.config == nil || server.ID != DefaultMediaServerID {
		return server
	}
	out := *server
	if live := n.current.Load(); live != nil {
		out.IP, out.HookIP, out.Secret = live.IP, live.HookIP, live.Secret
		out.Type, out.Ports, out.Status = live.Type, live.Ports, live.Status
		out.HookAliveInterval, out.managed = live.HookAliveInterval, live.managed
	}
	out.SDPIP = n.config.MediaSnapshot().SDPIP
	return &out
}
