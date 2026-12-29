package zlm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

const (
	openRtpServer    = `/index/api/openRtpServer`
	connectRtpServer = `/index/api/connectRtpServer`
	closeRtpServer   = `/index/api/closeRtpServer`
)

type OpenRTPServerResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Port int    `json:"port"` // 接收端口，方便获取随机端口号
}
type OpenRTPServerRequest struct {
	Port     int    `json:"port"`      // 接收端口，0 则为随机端口
	TCPMode  int8   `json:"tcp_mode"`  // 0 udp 模式，1 tcp 被动模式, 2 tcp 主动模式。 (兼容 enable_tcp 为 0/1)
	StreamID string `json:"stream_id"` // 该端口绑定的流 ID，该端口只能创建这一个流(而不是根据 ssrc 创建多个)
	SSRC     uint64 `json:"ssrc"`      // 防串流：非零时 ZLM 只接收匹配该 SSRC 的 RTP 包，0 则不过滤
}

// OpenRTPServer 创建 GB28181 RTP 接收端口，如果该端口接收数据超时，则会自动被回收(不用调用 closeRtpServer 接口)
// https://docs.zlmediakit.com/zh/guide/media_server/restful_api.html#_24%E3%80%81-index-api-openrtpserver
func (e *Engine) OpenRTPServer(in OpenRTPServerRequest) (*OpenRTPServerResponse, error) {
	body, err := struct2map(in)
	if err != nil {
		return nil, err
	}
	var resp OpenRTPServerResponse
	if err := e.post(openRtpServer, body, &resp); err != nil {
		return nil, err
	}
	if err := e.ErrHandle(resp.Code, resp.Msg); err != nil {
		return nil, err
	}
	return &resp, nil
}

type CloseRTPServerRequest struct {
	StreamID string `json:"stream_id"` // 调用 openRtpServer 接口时提供的流 ID
}

type CloseRTPServerResponse struct {
	Code int `json:"code"`
	Hit  int `json:"hit"` // 是否找到记录并关闭
}

// CloseRTPServer 关闭 GB28181 RTP 接收端口
// https://docs.zlmediakit.com/zh/guide/media_server/restful_api.html#_25%E3%80%81-index-api-closertpserver
func (e *Engine) CloseRTPServer(in CloseRTPServerRequest) (*CloseRTPServerResponse, error) {
	body, err := struct2map(in)
	if err != nil {
		return nil, err
	}
	var resp CloseRTPServerResponse
	if err := e.post(closeRtpServer, body, &resp); err != nil {
		return nil, err
	}
	if err := e.ErrHandle(resp.Code, "rtp close err"); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ConnectRTPServer starts the outbound TCP receive connection on an already
// opened mode-2 RTP service. Both C++ ZLM and Go-ZLM use the same API.
func (e *Engine) ConnectRTPServer(ctx context.Context, streamID, host string, port int) error {
	body, err := json.Marshal(map[string]any{"secret": e.cfg.Secret, "stream_id": streamID, "dst_url": host, "dst_port": port})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.URL+connectRtpServer, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// The server dial itself has a 5s timeout. Allow a little response margin.
	cli := *e.cli
	cli.Timeout = 7 * time.Second
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("connectRtpServer HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code *int   `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if result.Code == nil {
		return fmt.Errorf("connectRtpServer missing code")
	}
	return e.ErrHandle(*result.Code, result.Msg)
}

// SetRTPTimeoutPaused controls the existing RTP process; success requires an
// explicit ZLM code=0, not merely an HTTP response.
func (e *Engine) SetRTPTimeoutPaused(ctx context.Context, streamID string, paused bool, seconds uint32) error {
	path := "/index/api/resumeRtpCheck"
	params := map[string]any{"secret": e.cfg.Secret, "stream_id": streamID, "app": "rtp", "vhost": "__defaultVhost__"}
	if paused {
		path = "/index/api/pauseRtpCheck"
		params["pause_seconds"] = seconds
	}
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("RTP timeout check HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code *int   `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if result.Code == nil {
		return fmt.Errorf("RTP timeout check missing code")
	}
	return e.ErrHandle(*result.Code, result.Msg)
}
