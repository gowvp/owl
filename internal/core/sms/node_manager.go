package sms

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/pkg/zlm"
	"github.com/ixugo/goddd/pkg/orm"
)

// WebhookSecretLength 是启动时生成的媒体回调密钥长度。
const WebhookSecretLength = 6

// WebhookSecretParam 是媒体回调地址携带随机密钥的查询参数名。
const WebhookSecretParam = "owl_secret"

type NodeManager struct {
	host    EngineHost
	engines *EngineSwitch
	current atomic.Pointer[MediaServer]
	storer  Storer
	config  *conf.Bootstrap

	drivers       map[string]Driver
	webhookSecret string
}

// NewNodeManager 生成本次运行的媒体回调密钥，重连时保持不变。
func NewNodeManager(storer Storer) *NodeManager {
	n := NodeManager{
		storer:        storer,
		drivers:       make(map[string]Driver),
		webhookSecret: orm.GenerateRandomString(WebhookSecretLength),
	}
	n.RegisterDriver(ProtocolZLMediaKit, NewZLMDriver())
	n.RegisterDriver(ProtocolLalmax, NewLalmaxDriver())
	return &n
}

// WebhookSecret 返回本次运行的回调密钥，未初始化时返回空值以便认证拒绝请求。
func (n *NodeManager) WebhookSecret() string {
	if n == nil {
		return ""
	}
	return n.webhookSecret
}

// webhookURL 构造带启动密钥的媒体回调基址。
func (n *NodeManager) webhookURL(server *MediaServer, serverPort int) string {
	return fmt.Sprintf("http://%s:%d/webhook?%s=%s", server.HookIP, serverPort, WebhookSecretParam, n.webhookSecret)
}

func (n *NodeManager) RegisterDriver(name string, driver Driver) {
	n.drivers[name] = driver
}

func (n *NodeManager) getDriver(name string) (Driver, error) {
	if name == "" {
		name = "zlm"
	}
	d, ok := n.drivers[name]
	if !ok {
		return nil, fmt.Errorf("driver [%s] not found", name)
	}
	return d, nil
}

// Close 停止当前引擎并回收资源。
func (n *NodeManager) Close() {
	if n.engines != nil {
		if err := n.engines.Close(context.Background()); err != nil {
			slog.Error("关闭流媒体引擎失败", "err", err)
		}
	}
}

// Run 初始化默认媒体配置，运行时连接由 StartEngine 管理。
func (n *NodeManager) Run(bc *conf.Bootstrap) error {
	n.config = bc
	ctx := context.Background()

	cfg := bc.Media
	setValueFn := func(ms *MediaServer) {
		ms.ID = DefaultMediaServerID
		ms.IP = cfg.IP
		ms.Ports.HTTP = cfg.HTTPPort
		ms.Secret = cfg.Secret
		ms.Type = cfg.Type
		// TODO: 应该读取环境变量
		if ms.Type == "" {
			ms.Type = ProtocolZLMediaKit
		}
		ms.Status = false
		ms.RTPPortRange = cfg.RTPPortRange
		ms.HookIP = cfg.WebHookIP
		ms.SDPIP = cfg.SDPIP
	}

	ms := MediaServer{ID: DefaultMediaServerID}
	if err := n.storer.MediaServer().Update(ctx, &ms, func(b *MediaServer) error {
		setValueFn(b)
		return nil
	}); err != nil {
		if !orm.IsErrRecordNotFound(err) {
			return err
		}
		ms = MediaServer{}
		setValueFn(&ms)
		if err := n.storer.MediaServer().Create(ctx, &ms); err != nil {
			return err
		}
	}

	return nil
}

// IsOnline 返回当前引擎的连接状态。
func (n *NodeManager) IsOnline(serverID string) bool {
	node := n.current.Load()
	return node != nil && serverID == node.ID && node.Status
}

// OpenRTPServer 开启RTP服务器
func (n *NodeManager) OpenRTPServer(server *MediaServer, in zlm.OpenRTPServerRequest) (*zlm.OpenRTPServerResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.OpenRTPServer(context.Background(), server, &in)
}

// ConnectRTPServer activates an already allocated mode-2 RTP receiver.
func (n *NodeManager) ConnectRTPServer(ctx context.Context, server *MediaServer, streamID, host string, port int) error {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return err
	}
	connector, ok := driver.(interface {
		ConnectRTPServer(context.Context, *MediaServer, string, string, int) error
	})
	if !ok {
		return fmt.Errorf("当前媒体引擎不支持 TCP 主动收流")
	}
	return connector.ConnectRTPServer(ctx, server, streamID, host, port)
}

// CloseRTPServer 关闭RTP服务器
func (n *NodeManager) CloseRTPServer(server *MediaServer, in zlm.CloseRTPServerRequest) (*zlm.CloseRTPServerResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.CloseRTPServer(context.Background(), server, &in)
}

// CloseStreams 关闭指定流
func (n *NodeManager) CloseStreams(server *MediaServer, in zlm.CloseStreamsRequest) (*zlm.CloseStreamsResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.CloseStreams(context.Background(), server, &in)
}

// CreateStreamProxy 添加流代理
func (n *NodeManager) CreateStreamProxy(server *MediaServer, in AddStreamProxyRequest) (*zlm.AddStreamProxyResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.AddStreamProxy(context.Background(), server, &in)
}

func (n *NodeManager) GetSnapshot(server *MediaServer, in GetSnapRequest) ([]byte, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.GetSnapshot(context.Background(), server, &in)
}

func (n *NodeManager) GetStreamLiveAddr(server *MediaServer, httpPrefix, host, app, stream, token string) StreamLiveAddr {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return StreamLiveAddr{Label: err.Error()}
	}
	return driver.GetStreamLiveAddr(context.Background(), server, httpPrefix, host, app, stream, token)
}

// GetMediaInfo 获取指定流的详细音视频轨道信息
func (n *NodeManager) GetMediaInfo(server *MediaServer, app, stream string) ([]zlm.MediaItem, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.GetMediaInfo(context.Background(), server, app, stream)
}

// StartRecord 开始录制指定流
func (n *NodeManager) StartRecord(server *MediaServer, in zlm.StartRecordRequest) (*zlm.StartRecordResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.StartRecord(context.Background(), server, &in)
}

// StopRecord 停止录制指定流
func (n *NodeManager) StopRecord(server *MediaServer, in zlm.StopRecordRequest) (*zlm.StopRecordResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.StopRecord(context.Background(), server, &in)
}

// GetMediaList 批量获取所有在线流列表（含录制状态）
func (n *NodeManager) GetMediaList(server *MediaServer) (*zlm.GetMediaListResponse, error) {
	driver, err := n.getDriver(server.Type)
	if err != nil {
		return nil, err
	}
	return driver.GetMediaList(context.Background(), server)
}

func (n *NodeManager) SetRTPTimeoutPaused(ctx context.Context, ms *MediaServer, stream string, paused bool, seconds uint32) error {
	driver, err := n.getDriver(ms.Type)
	if err != nil {
		return err
	}
	controller, ok := driver.(interface {
		SetRTPTimeoutPaused(context.Context, *MediaServer, string, bool, uint32) error
	})
	if !ok {
		return fmt.Errorf("当前媒体引擎不支持回放暂停超时保护")
	}
	return controller.SetRTPTimeoutPaused(ctx, ms, stream, paused, seconds)
}
