// Package devicepush delivers selected notification events to chat robots.
package devicepush

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/notify"
)

type provider struct {
	name, host, path, key string
}

var providers = [...]provider{
	{"企业微信", "qyapi.weixin.qq.com", "/cgi-bin/webhook/send", "key"},
	{"钉钉", "oapi.dingtalk.com", "/robot/send", "access_token"},
	{"飞书", "open.feishu.cn", "/open-apis/bot/v2/hook/", ""},
}

func bots(cfg conf.DevicePush) [3]conf.Bot { return [3]conf.Bot{cfg.WeCom, cfg.DingTalk, cfg.Feishu} }

func (p provider) valid(b conf.Bot) bool {
	if b.URL == "" {
		return b.Secret == ""
	}
	if len(b.URL) > 2048 || len(b.Secret) > 256 || (p.key == "key" && b.Secret != "") {
		return false
	}
	u, err := url.Parse(b.URL)
	if err != nil || u.Scheme != "https" || u.Host != p.host || u.User != nil || u.Fragment != "" || u.RawPath != "" {
		return false
	}
	if p.key == "" {
		id, ok := strings.CutPrefix(u.Path, p.path)
		return ok && id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\ ") && u.RawQuery == ""
	}
	q, err := url.ParseQuery(u.RawQuery)
	return err == nil && u.Path == p.path && len(q) == 1 && len(q[p.key]) == 1 && strings.TrimSpace(q.Get(p.key)) != ""
}

func Validate(cfg conf.DevicePush) error {
	for i, b := range bots(cfg) {
		if !providers[i].valid(b) {
			return fmt.Errorf("请检查%s机器人的 Webhook 地址和签名密钥", providers[i].name)
		}
	}
	if !cfg.HasBot() && cfg.HasEvents() {
		return errors.New("请至少配置一个机器人")
	}
	return nil
}

func signature(key, message string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(message))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (p provider) request(ctx context.Context, b conf.Bot, text string, now time.Time) (*http.Request, error) {
	if b.URL == "" || !p.valid(b) {
		return nil, errors.New("机器人配置无效")
	}
	u, _ := url.Parse(b.URL)
	payload := map[string]any{}
	if p.key == "" {
		payload["msg_type"] = "text"
		payload["content"] = map[string]string{"text": text}
		if b.Secret != "" {
			ts := strconv.FormatInt(now.Unix(), 10)
			payload["timestamp"] = ts
			payload["sign"] = signature(ts+"\n"+b.Secret, "")
		}
	} else {
		payload["msgtype"] = "text"
		payload["text"] = map[string]string{"content": text}
		if b.Secret != "" {
			ts := strconv.FormatInt(now.UnixMilli(), 10)
			q := u.Query()
			q.Set("timestamp", ts)
			q.Set("sign", signature(b.Secret, ts+"\n"+b.Secret))
			u.RawQuery = q.Encode()
		}
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("机器人地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

type delivery struct {
	bot  conf.Bot
	text string
}
type outbox struct {
	sync.Mutex
	running bool
	pending chan delivery
}

type Sender struct {
	client http.Client
	queues [3]outbox
}

func New() *Sender {
	s := &Sender{client: http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for i := range s.queues {
		s.queues[i].pending = make(chan delivery, 32)
	}
	return s
}

// Separate bounded queues preserve order without blocking SIP or each other.
// Workers exit when drained. A full queue drops the new event.
func (s *Sender) Notify(cfg conf.DevicePush, id, name string, online bool) {
	if (online && !cfg.Online) || (!online && !cfg.Offline) {
		return
	}
	state := "离线"
	if online {
		state = "上线"
	}
	text := fmt.Sprintf("【Owl】设备%s\n名称：%s\n编号：%s\n时间：%s", state, name, id, time.Now().Format(time.DateTime))
	s.enqueue(cfg, text)
}

func (s *Sender) NotifyEvent(cfg conf.DevicePush, key notify.Kind, message string) {
	enabled := false
	switch key {
	case notify.GBAlarm:
		enabled = cfg.GBAlarm
	case notify.AIAlarm:
		enabled = cfg.AIAlarm
	case notify.SystemWarning:
		enabled = cfg.SystemWarning
	}
	if enabled {
		s.enqueue(cfg, "【Owl】"+message)
	}
}

func (s *Sender) enqueue(cfg conf.DevicePush, text string) {
	for i, b := range bots(cfg) {
		if b.URL == "" {
			continue
		}
		q := &s.queues[i]
		q.Lock()
		select {
		case q.pending <- delivery{b, text}:
			if !q.running {
				q.running = true
				go s.drain(i)
			}
		default:
		}
		q.Unlock()
	}
}

func (s *Sender) drain(i int) {
	q := &s.queues[i]
	for {
		q.Lock()
		select {
		case item := <-q.pending:
			q.Unlock()
			_ = s.send(context.Background(), i, item)
		default:
			q.running = false
			q.Unlock()
			return
		}
	}
}

func (s *Sender) Test(ctx context.Context, cfg conf.DevicePush, platform string) error {
	for i, key := range []string{"wecom", "dingtalk", "feishu"} {
		if key == platform {
			return s.send(ctx, i, delivery{bots(cfg)[i], "【Owl】设备通知测试，机器人连接正常。"})
		}
	}
	return errors.New("未知机器人")
}

func (s *Sender) send(ctx context.Context, i int, item delivery) error {
	req, err := providers[i].request(ctx, item.bot, item.text, time.Now())
	if err != nil {
		return err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return errors.New("机器人连接失败")
	}
	defer res.Body.Close()
	var reply struct {
		ErrCode    *int `json:"errcode"`
		Code       *int `json:"code"`
		StatusCode *int `json:"StatusCode"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&reply) != nil {
		return errors.New("机器人响应异常")
	}
	code := reply.ErrCode
	if providers[i].key == "" {
		code = reply.Code
		if code == nil {
			code = reply.StatusCode
		}
	}
	if code == nil || *code != 0 {
		return errors.New("推送失败，请检查地址、签名或关键词限制")
	}
	return nil
}
