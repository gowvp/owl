package sms

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
)

func TestRemoteSwitchPreservesCurrentOnProbeFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    EngineMode
		status  int
		body    string
		timeout bool
	}{
		{"zlm status", EngineRemoteZLM, 401, `{"code":0,"data":[{}]}`, false},
		{"zlm auth", EngineRemoteZLM, 200, `{"code":-100,"msg":"denied"}`, false},
		{"zlm missing code", EngineRemoteZLM, 200, `{"data":[{}]}`, false},
		{"zlm empty config", EngineRemoteZLM, 200, `{"code":0,"data":[]}`, false},
		{"lal status", EngineLal, 401, `{"code":0,"data":{}}`, false},
		{"lal bad code", EngineLal, 200, `{"code":1,"msg":"denied"}`, false},
		{"lal empty config", EngineLal, 200, `{"code":0,"data":{}}`, false},
		{"zlm timeout", EngineRemoteZLM, 200, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch tc.mode {
				case EngineRemoteZLM:
					if r.Method != "POST" || r.URL.Path != "/index/api/getServerConfig" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
					var in map[string]string
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["secret"] != "remote-fixture" {
						t.Error("incorrect remote secret")
					}
				case EngineLal:
					if r.Method != "GET" || r.URL.Path != "/api/config/svr_config" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
				}
				if tc.timeout {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer remote.Close()
			cfg := conf.DefaultConfig()
			cfg.Media.Engine = string(EngineGoZLM)
			cfg.Media.Secret = "remote-fixture"
			host, port, _ := net.SplitHostPort(strings.TrimPrefix(remote.URL, "http://"))
			cfg.Media.IP = host
			cfg.Media.HTTPPort, _ = strconv.Atoi(port)
			cfg.ConfigPath = filepath.Join(t.TempDir(), "config.toml")
			if err := conf.WriteConfig(&cfg, cfg.ConfigPath); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(cfg.ConfigPath)
			local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/index/api/getServerConfig" {
					fmt.Fprint(w, `{"code":0,"data":[{}]}`)
					return
				}
				fmt.Fprint(w, `{"code":0,"changed":1}`)
			}))
			defer local.Close()
			var stopped atomic.Int32
			n := NewNodeManager(nil)
			n.config = &cfg
			n.StartEngine(EngineHost{Context: t.Context(), Launch: func(_ context.Context, _ EngineMode, n *NodeManager, _ *MediaServer) (func() error, error) {
				if err := n.SetEmbeddedManagement(strings.TrimPrefix(local.URL, "http://"), "local-fixture"); err != nil {
					return nil, err
				}
				return func() error { stopped.Add(1); return n.SetEmbeddedManagement("", "") }, nil
			}})
			defer n.Close()
			old := n.current.Load()
			start := time.Now()
			if _, err := n.SwitchEngine(tc.mode, true); err == nil {
				t.Fatal("unreachable target accepted")
			}
			if time.Since(start) > 7*time.Second {
				t.Fatal("probe exceeded time bound")
			}
			if n.current.Load() != old || stopped.Load() != 0 || requests.Load() != 1 || n.EngineStatus().Active != EngineGoZLM || !n.EngineStatus().Online {
				t.Fatalf("old runtime changed: stopped=%d requests=%d status=%+v", stopped.Load(), requests.Load(), n.EngineStatus())
			}
			after, _ := os.ReadFile(cfg.ConfigPath)
			if string(before) != string(after) || cfg.MediaSnapshot().Engine != string(EngineGoZLM) {
				t.Fatal("preference modified")
			}
		})
	}
}

func TestRemoteSwitchOnlinePreflightBeforeStop(t *testing.T) {
	var called, stopped atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := called.Add(1)
		if count == 1 && (r.URL.Path != "/index/api/getServerConfig" || stopped.Load() != 0) {
			t.Error("preflight did not precede stopping")
		}
		if r.URL.Path == "/index/api/getServerConfig" {
			fmt.Fprint(w, `{"code":0,"data":[{}]}`)
			return
		}
		if stopped.Load() != 1 {
			t.Error("remote hook setup before old stop")
		}
		fmt.Fprint(w, `{"code":0,"changed":1}`)
	}))
	defer remote.Close()
	cfg := conf.DefaultConfig()
	cfg.Media.Engine = string(EngineGoZLM)
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(remote.URL, "http://"))
	cfg.Media.IP = host
	cfg.Media.HTTPPort, _ = strconv.Atoi(port)
	cfg.ConfigPath = filepath.Join(t.TempDir(), "config.toml")
	n := NewNodeManager(nil)
	n.config = &cfg
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index/api/getServerConfig" {
			fmt.Fprint(w, `{"code":0,"data":[{}]}`)
			return
		}
		fmt.Fprint(w, `{"code":0,"changed":1}`)
	}))
	defer local.Close()
	n.StartEngine(EngineHost{Context: t.Context(), Launch: func(_ context.Context, _ EngineMode, n *NodeManager, _ *MediaServer) (func() error, error) {
		if err := n.SetEmbeddedManagement(strings.TrimPrefix(local.URL, "http://"), "local-fixture"); err != nil {
			return nil, err
		}
		return func() error { stopped.Add(1); return n.SetEmbeddedManagement("", "") }, nil
	}})
	defer n.Close()
	if _, err := n.SwitchEngine(EngineRemoteZLM, true); err != nil {
		t.Fatal(err)
	}
	if stopped.Load() != 1 || called.Load() < 1 || cfg.MediaSnapshot().Engine != string(EngineRemoteZLM) {
		t.Fatal("target not switched")
	}
}
