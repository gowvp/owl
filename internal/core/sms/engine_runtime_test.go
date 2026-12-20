package sms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gowvp/owl/internal/conf"
)

type startupDriver struct{ Driver }

// Connect 隔离外部服务，让启动优先级测试不依赖网络。
func (startupDriver) Connect(context.Context, *MediaServer) error { return nil }

// Setup 模拟服务已经接受回调设置。
func (startupDriver) Setup(context.Context, *MediaServer, string) error { return nil }

// TestEngineStartup 验证不同安装条件下的真实启动顺序与偏好隔离。
func TestEngineStartup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		preference EngineMode
		failGo     bool
		want       EngineMode
		launches   int
	}{
		{"auto", "", false, EngineGoZLM, 1},
		{"legacy native", legacyNativeZLM, false, EngineGoZLM, 1},
		{"explicit external loopback", EngineRemoteZLM, false, EngineRemoteZLM, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := conf.DefaultConfig()
			cfg.Media.Engine = string(tc.preference)
			n := NewNodeManager(nil)
			n.config = &cfg
			n.RegisterDriver(ProtocolZLMediaKit, startupDriver{})
			launches, owners := 0, 0
			n.StartEngine(EngineHost{Context: t.Context(),
				Launch: func(_ context.Context, mode EngineMode, _ *NodeManager, _ *MediaServer) (func() error, error) {
					launches++
					if mode == EngineGoZLM && tc.failGo {
						return nil, errors.New("bind")
					}
					owners++
					return func() error { owners--; return nil }, nil
				}})
			status := n.EngineStatus()
			n.Close()
			if owners != 0 || launches != tc.launches || status.Active != tc.want || cfg.Media.Engine != string(tc.preference) {
				t.Fatalf("status=%+v launches=%d owners=%d", status, launches, owners)
			}
		})
	}
}

// TestRefreshEngineSyncsReceiveAddress checks that changing the saved SDP IP
// updates ZLM without restarting the engine and that failed updates are retried.
func TestRefreshEngineSyncsReceiveAddress(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigPath = filepath.Join(t.TempDir(), "config.toml")
	cfg.Media.SDPIP = "192.0.2.10"
	var mu sync.Mutex
	var updates []string
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index/api/getServerConfig":
			fmt.Fprint(w, `{"code":0,"data":[{}]}`)
		case "/index/api/setServerConfig":
			var v map[string]any
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
				t.Error(err)
				http.Error(w, "invalid JSON", http.StatusBadRequest)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			updates = append(updates, fmt.Sprint(v["rtc.externIP"]))
			if fail {
				fmt.Fprint(w, `{"code":-1,"msg":"failed to apply"}`)
				return
			}
			fmt.Fprint(w, `{"code":0,"changed":1}`)
		default:
			t.Errorf("unexpected ZLM request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	n := NewNodeManager(nil)
	n.config = &cfg
	if err := n.SetEmbeddedManagement(strings.TrimPrefix(srv.URL, "http://"), "fixture"); err != nil {
		t.Fatal(err)
	}
	node := engineNode(cfg.Media, EngineGoZLM)
	if err := n.refreshEngine(t.Context(), &node); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(next *conf.Bootstrap) error {
		next.Media.SDPIP = "198.51.100.20"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	if err := n.refreshEngine(t.Context(), &node); err == nil || node.SDPIP != "192.0.2.10" || node.Status {
		t.Fatalf("failed setup must not mark the new address as applied: address=%s online=%v err=%v", node.SDPIP, node.Status, err)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	for range 2 {
		if err := n.refreshEngine(t.Context(), &node); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"192.0.2.10,127.0.0.1", "198.51.100.20,127.0.0.1", "198.51.100.20,127.0.0.1"}
	if !slices.Equal(updates, want) || node.SDPIP != "198.51.100.20" || !node.Status {
		t.Fatalf("updates=%v, address=%s online=%v", updates, node.SDPIP, node.Status)
	}
}
