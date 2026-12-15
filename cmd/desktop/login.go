//go:build desktop

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/gowvp/owl/desktop"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// Transient only. The private restart pipe carries the form to the selected
// origin without putting credentials in argv, the environment or desktop.json.
type loginAttempt struct {
	Action   string `json:"action"`
	Address  string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
	Auto     bool   `json:"auto"`
}

func (a loginAttempt) target() (desktop.Connection, error) {
	if a.Address == "" {
		return desktop.DefaultConnection(), nil
	}
	return desktop.NormalizeConnection(desktop.Connection{Mode: "remote", Address: a.Address})
}

func checkLoginPage(ctx context.Context, c desktop.Connection) error {
	client := http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.WebURL(), nil)
	if err != nil {
		return errors.New("地址无效")
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("无法连接服务端，请检查地址、网络或证书")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("服务端未返回登录页面（HTTP %d）", res.StatusCode)
	}
	return nil
}

func loginEvent(w application.Window, webURL, kind string, value any) {
	u, err := url.Parse(webURL)
	if err != nil {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	w.ExecJS(fmt.Sprintf(`if(window===window.top && location.origin===%q){window.dispatchEvent(new CustomEvent("owl-connection-%s",{detail:%s}));}`, u.Scheme+"://"+u.Host, kind, data))
}
