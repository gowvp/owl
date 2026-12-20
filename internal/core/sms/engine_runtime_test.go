package sms

import (
	"context"
	"errors"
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
		name           string
		preference     EngineMode
		native, failGo bool
		want           EngineMode
		launches       int
	}{
		{"auto", "", true, false, EngineGoZLM, 1},
		{"auto native", "", true, true, EngineNativeZLM, 2},
		{"auto lal", "", false, true, EngineLal, 1},
		{"explicit missing", EngineNativeZLM, false, false, EngineGoZLM, 1},
		{"explicit native", EngineNativeZLM, true, false, EngineNativeZLM, 1},
		{"explicit external loopback", EngineRemoteZLM, true, false, EngineRemoteZLM, 0},
		{"explicit lal", EngineLal, true, false, EngineLal, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := conf.DefaultConfig()
			cfg.Media.Engine = string(tc.preference)
			n := NewNodeManager(nil)
			n.config = &cfg
			n.RegisterDriver(ProtocolZLMediaKit, startupDriver{})
			n.RegisterDriver(ProtocolLalmax, startupDriver{})
			launches, owners := 0, 0
			n.StartEngine(EngineHost{Context: t.Context(), NativeAvailable: func() bool { return tc.native },
				Launch: func(_ context.Context, mode EngineMode, _ *NodeManager, _ *MediaServer) (func() error, error) {
					launches++
					if mode == EngineGoZLM && tc.failGo {
						return nil, errors.New("bind")
					}
					if mode == EngineNativeZLM && !tc.native {
						t.Fatal("unavailable native selected")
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
