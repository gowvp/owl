package devicepush

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/notify"
)

func testConfig() conf.DevicePush {
	return conf.DevicePush{Online: true, Offline: true,
		WeCom:    conf.Bot{URL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=example"},
		DingTalk: conf.Bot{URL: "https://oapi.dingtalk.com/robot/send?access_token=example", Secret: "abc"},
		Feishu:   conf.Bot{URL: "https://open.feishu.cn/open-apis/bot/v2/hook/example", Secret: "abc"},
	}
}

func TestRobotFormats(t *testing.T) {
	cfg := testConfig()
	if err := Validate(cfg); err != nil {
		t.Fatal(err)
	}
	for i, bot := range bots(cfg) {
		r, err := providers[i].request(context.Background(), bot, "设备上线", time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			MsgType         string                   `json:"msgtype"`
			Text            struct{ Content string } `json:"text"`
			FeishuType      string                   `json:"msg_type"`
			Content         struct{ Text string }    `json:"content"`
			Timestamp, Sign string
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if payload.FeishuType != "text" || payload.Content.Text != "设备上线" || payload.Timestamp != "1700000000" || payload.Sign != "VIS10b0EBvzzSdFnuk4tznEmK5wHaruvf/WnViv2yR4=" {
				t.Fatal(payload)
			}
		} else if payload.MsgType != "text" || payload.Text.Content != "设备上线" {
			t.Fatal(payload)
		}
		if i == 1 && (r.URL.Query().Get("sign") != "op8PfVzJL3l7ytCWjPLUMemWOtOBySrLOe22d7A7me4=" || r.URL.Query().Get("timestamp") != "1700000000000") {
			t.Fatal("invalid signature")
		}
	}
}

func TestBotURL(t *testing.T) {
	cfg := testConfig()
	for _, u := range []string{"http://127.0.0.1", "https://qyapi.weixin.qq.com.evil.test/cgi-bin/webhook/send?key=x", "https://x@qyapi.weixin.qq.com/cgi-bin/webhook/send?key=x", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=x&key=y", cfg.Feishu.URL} {
		cfg.WeCom.URL = u
		if Validate(cfg) == nil {
			t.Fatal(u)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDropFailureAndPreserveOrder(t *testing.T) {
	s := New()
	cfg := testConfig()
	calls := make(chan string, 10)
	s.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		calls <- r.URL.Host + string(raw)
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	s.Notify(conf.DevicePush{WeCom: cfg.WeCom}, "disabled", "", true)
	s.Notify(cfg, "dev1", "前门", true)
	s.Notify(cfg, "dev1", "前门", false)
	seen := map[string]int{}
	for range 6 {
		select {
		case msg := <-calls:
			host, _, _ := strings.Cut(msg, "{")
			if !strings.Contains(msg, "dev1") || !strings.Contains(msg, "前门") || seen[host] > 1 || !strings.Contains(msg, []string{"上线", "离线"}[seen[host]]) {
				t.Fatal(msg)
			}
			seen[host]++
		case <-time.After(time.Second):
			t.Fatal("delivery timeout")
		}
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
}

func TestTestMessageRejectsBusinessError(t *testing.T) {
	s := New()
	s.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"errcode":40001,"code":12,"errmsg":"secret"}`))}, nil
	})
	for _, platform := range []string{"wecom", "dingtalk", "feishu"} {
		if err := s.Test(context.Background(), testConfig(), platform); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal(err)
		}
	}
}

func TestNotificationCategories(t *testing.T) {
	for _, tc := range []struct {
		kind notify.Kind
		cfg  conf.DevicePush
	}{
		{notify.GBAlarm, conf.DevicePush{GBAlarm: true}},
		{notify.AIAlarm, conf.DevicePush{AIAlarm: true}},
		{notify.SystemWarning, conf.DevicePush{SystemWarning: true}},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			if Validate(tc.cfg) == nil {
				t.Fatal("enabled event requires a bot")
			}
			s := New()
			calls := make(chan string, 4)
			s.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				calls <- string(raw)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"errcode":0}`))}, nil
			})
			cfg := tc.cfg
			cfg.WeCom = testConfig().WeCom
			for _, kind := range []notify.Kind{notify.GBAlarm, notify.AIAlarm, notify.SystemWarning, "unknown"} {
				if kind != tc.kind {
					s.NotifyEvent(cfg, kind, "disabled")
				}
			}
			s.NotifyEvent(cfg, tc.kind, "enabled")
			select {
			case msg := <-calls:
				if !strings.Contains(msg, "enabled") {
					t.Fatal(msg)
				}
			case <-time.After(time.Second):
				t.Fatal("delivery timeout")
			}
		})
	}
}
