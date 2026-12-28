package sms

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gowvp/owl/pkg/lalmax"
	"github.com/gowvp/owl/pkg/zlm"
)

const remoteProbeTimeout = 5 * time.Second
const maxProbeBody = 1 << 20

// Separate transport deliberately avoids both embedded credentials and environment
// proxies. Never follow redirects with credentials intended for the target server.
var remoteProbeClient = &http.Client{
	Timeout:       remoteProbeTimeout,
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (n *NodeManager) probeEngine(ctx context.Context, mode EngineMode) error {
	if mode != EngineRemoteZLM && mode != EngineLal {
		return nil
	}
	node := engineNode(n.config.MediaSnapshot(), mode)
	driver, err := n.getDriver(node.Type)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, remoteProbeTimeout)
	defer cancel()
	return driver.ProbeRemote(ctx, &node)
}

// queryRemoteConfig parses a bounded response from the read-only management API.
// Do not include remote response bodies, credentials or endpoint URLs in errors.
func queryRemoteConfig(ctx context.Context, method, endpoint string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("无效媒体 API 地址")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := remoteProbeClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("媒体 API 连接失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("媒体 API HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody+1))
	if err != nil || len(raw) > maxProbeBody {
		return errors.New("媒体 API 响应读取失败或过大")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("媒体 API 响应格式错误")
	}
	return nil
}

func (d *ZLMDriver) ProbeRemote(ctx context.Context, ms *MediaServer) error {
	cfg := externalManagementConfig(ms)
	body, err := json.Marshal(map[string]string{"secret": cfg.Secret})
	if err != nil {
		return err
	}
	var resp struct {
		Code *int                      `json:"code"`
		Data []zlm.GetServerConfigData `json:"data"`
	}
	if err := queryRemoteConfig(ctx, http.MethodPost, cfg.URL+"/index/api/getServerConfig", body, &resp); err != nil {
		return err
	}
	if resp.Code == nil || *resp.Code != zlm.Success || len(resp.Data) == 0 {
		return errors.New("ZLM 配置 API 不可用或鉴权失败")
	}
	return nil
}

func (l *LalmaxDriver) ProbeRemote(ctx context.Context, ms *MediaServer) error {
	// Existing LAL management API uses GET without a secret. Require successful
	// HTTP and API status, and the same address fields Connect depends on.
	var resp struct {
		Code *int                            `json:"code"`
		Data *lalmax.GetServerConfigResponse `json:"data"`
	}
	if err := queryRemoteConfig(ctx, http.MethodGet, externalManagementConfig(ms).URL+"/api/config/svr_config", nil, &resp); err != nil {
		return err
	}
	if resp.Code == nil || lalmax.ErrHandle(*resp.Code, "") != nil || resp.Data == nil ||
		resp.Data.RtmpConfig.Addr == "" || resp.Data.RtspConfig.Addr == "" {
		return errors.New("LAL 配置 API 不可用或鉴权失败")
	}
	return nil
}
