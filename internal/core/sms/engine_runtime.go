package sms

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/ixugo/goddd/pkg/reason"
)

// EngineHost 由宿主提供监听能力，业务层统一决定何时启动或回收。
type EngineHost struct {
	Context context.Context
	Launch  func(context.Context, EngineMode, *NodeManager, *MediaServer) (func() error, error)
}

type EngineStatus struct {
	Preferred EngineMode          `json:"preferred"`
	Active    EngineMode          `json:"active"`
	Online    bool                `json:"online"`
	Available map[EngineMode]bool `json:"available"`
}

// availability 区分安装条件和网络状态，断网不影响选择。
func (n *NodeManager) availability() EngineAvailability {
	m := n.config.MediaSnapshot()
	endpoint := m.IP != "" && m.HTTPPort > 0 && m.HTTPPort <= 65535
	return EngineAvailability{GoZLM: true, RemoteZLM: endpoint, Lal: endpoint}
}

// StartEngine 仅在启动时应用优先级，远端离线也保持选择。
func (n *NodeManager) StartEngine(host EngineHost) {
	n.host = host
	n.engines = NewEngineSwitch(EngineOperations{
		Check: func(mode EngineMode) error {
			if !n.availability().has(mode) {
				return ErrEngineUnavailable
			}
			return nil
		},
		Probe: n.probeEngine,
		Start: n.attachEngine,
		Save: func(mode EngineMode) error {
			if err := host.Context.Err(); err != nil {
				return err
			}
			if n.config.MediaSnapshot().Engine == string(mode) {
				return nil
			}
			return n.config.Update(func(next *conf.Bootstrap) error { next.Media.Engine = string(mode); return nil })
		},
	})
	cfg := n.config.MediaSnapshot()
	preferred := EngineMode(cfg.Engine)
	if preferred == "auto" {
		preferred = ""
	}
	avail := n.availability()
	avail.RemoteZLM = preferred == EngineRemoteZLM && avail.RemoteZLM
	mode, err := ResolveMediaEngine(preferred, cfg, avail)
	if err == nil {
		err = n.engines.Start(host.Context, mode)
	}
	if err == nil || host.Context.Err() != nil {
		return
	}
	slog.Error("媒体引擎启动失败", "mode", mode, "err", err)
}

// EngineStatus 在切换结束后读取偏好和当前连接状态。
func (n *NodeManager) EngineStatus() EngineStatus {
	n.engines.mu.Lock()
	defer n.engines.mu.Unlock()
	m := n.config.MediaSnapshot()
	a := n.availability()
	preference := EngineMode(cmp.Or(m.Engine, "auto"))
	if preference == legacyNativeZLM {
		preference = EngineGoZLM
	}
	return EngineStatus{Preferred: preference, Active: n.engines.active, Online: n.IsOnline(DefaultMediaServerID),
		Available: map[EngineMode]bool{EngineGoZLM: a.GoZLM, EngineRemoteZLM: a.RemoteZLM, EngineLal: a.Lal}}
}

// SwitchEngine 明确确认后由应用接管切换，浏览器断开不会中断回滚。
func (n *NodeManager) SwitchEngine(target EngineMode, confirm bool) (EngineStatus, error) {
	if !confirm {
		return EngineStatus{}, reason.ErrBadRequest.WithMsg("请确认切换会暂时中断媒体服务")
	}
	err := n.engines.Switch(n.host.Context, target)
	if errors.Is(err, ErrEngineUnavailable) {
		return EngineStatus{}, reason.ErrBadRequest.WithMsg("引擎无效、未配置或未安装")
	}
	if errors.Is(err, ErrEngineProbeFailed) {
		slog.Warn("目标媒体引擎预检失败", "mode", target, "err", err)
		return EngineStatus{}, reason.ErrServer.WithMsg("目标媒体引擎无法连接或鉴权失败，当前引擎和配置保持不变")
	}
	status := n.EngineStatus()
	if err != nil {
		slog.Error("切换媒体引擎失败", "mode", target, "err", err)
		msg := "切换失败，未保存新偏好，请检查媒体服务配置和端口"
		if status.Active == "" {
			msg = "切换失败，原引擎未能恢复，请检查媒体服务配置和端口"
		} else {
			msg += "，当前引擎为 " + string(status.Active)
		}
		return EngineStatus{}, reason.ErrServer.WithMsg(msg)
	}
	return status, nil
}

// engineNode 构造运行时副本，本地地址和协议覆盖不回写旧远端配置。
func engineNode(cfg conf.Media, mode EngineMode) MediaServer {
	node := MediaServer{managed: true, ID: DefaultMediaServerID, IP: cfg.IP, Secret: cfg.Secret, HookIP: cfg.WebHookIP, SDPIP: cfg.SDPIP, Type: ProtocolZLMediaKit, RTPPortRange: cfg.RTPPortRange}
	node.Ports.HTTP = cfg.HTTPPort
	if mode == EngineLal {
		node.Type = ProtocolLalmax
	}
	if mode == EngineGoZLM {
		node.IP = "127.0.0.1"
		node.HookIP = "127.0.0.1"
	}
	return node
}

// attachEngine 本地引擎必须就绪后才能保存，外部服务可以在 Owl 之后上线。
func (n *NodeManager) attachEngine(op context.Context, mode EngineMode) (StopEngine, error) {
	if err := n.host.Context.Err(); err != nil {
		return nil, err
	}
	node := engineNode(n.config.MediaSnapshot(), mode)
	ctx, cancel := context.WithCancel(n.host.Context)
	release := func() error { return nil }
	if mode == EngineGoZLM {
		var err error
		release, err = n.host.Launch(op, mode, n, &node)
		if err != nil {
			cancel()
			return nil, err
		}
		if err = n.refreshEngine(ctx, &node); err != nil {
			cancel()
			return nil, errors.Join(err, release())
		}
	}
	n.current.Store(&node)
	done := make(chan struct{})
	go func() { defer close(done); n.monitor(ctx, mode, node) }()
	return func(context.Context) error {
		cancel()
		<-done
		n.current.Store(nil)
		return release()
	}, nil
}

// refreshEngine 刷新媒体端口，并在重连或收流地址变更时同步 ZLM。
func (n *NodeManager) refreshEngine(ctx context.Context, node *MediaServer) error {
	driver, err := n.getDriver(node.Type)
	if err != nil {
		return err
	}
	online := node.Status
	if err := driver.Connect(ctx, node); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sdpIP := n.config.MediaSnapshot().SDPIP
	// 国标 INVITE 直接使用最新配置；ZLM 的 ICE 候选也要跟上，否则信令成功后仍会黑屏。
	if !online || (node.Type == ProtocolZLMediaKit && node.SDPIP != sdpIP) {
		next := *node
		next.SDPIP = sdpIP
		if err := driver.Setup(ctx, &next, n.webhookURL(&next, n.config.Server.HTTP.Port)); err != nil {
			node.Status = false
			return err
		}
		*node = next
	}
	node.Status = true
	return nil
}

// monitor 跟踪当前引擎的连接状态，断线只重连该引擎。
func (n *NodeManager) monitor(ctx context.Context, mode EngineMode, node MediaServer) {
	const healthyInterval = 10 * time.Second
	delay := time.Duration(0)
	if node.Status {
		delay = healthyInterval
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		next := node
		if mode == EngineRemoteZLM || mode == EngineLal {
			cfg := engineNode(n.config.MediaSnapshot(), mode)
			if cfg.IP != node.IP || cfg.Secret != node.Secret || cfg.HookIP != node.HookIP || cfg.Ports.HTTP != node.Ports.HTTP {
				next = cfg
			}
		}
		err := n.refreshEngine(ctx, &next)
		if ctx.Err() != nil {
			return
		}
		next.Status = err == nil
		delay = healthyInterval
		if err != nil {
			delay = time.Second
		}
		n.current.Store(&next)
		node = next
	}
}
