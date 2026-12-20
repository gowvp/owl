package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gowvp/go-zlmediakit/embedded"
	"github.com/gowvp/owl/internal/bgproc"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/sms"
)

// mediaHost 两个入口共享同一个生命周期，桌面端只在选择原生时启动守护进程。
func mediaHost(ctx context.Context, bc *conf.Bootstrap, opts Options) sms.EngineHost {
	path := opts.NativePath
	if path == "" {
		path = "./MediaServer"
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
	}
	return sms.EngineHost{Context: ctx, NativeAvailable: func() bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0)
	}, Launch: func(op context.Context, mode sms.EngineMode, n *sms.NodeManager, node *sms.MediaServer) (func() error, error) {
		if mode == sms.EngineGoZLM {
			return launchEmbedded(ctx, op, bc.ConfigDir, n, node)
		}
		return launchNative(ctx, path, bc.ConfigDir, opts.StartNative, node)
	}}
}

// mediaINI 兼容旧文件名，缺少文件时允许内嵌引擎使用默认配置。
func mediaINI(dir string) (string, error) {
	for _, name := range []string{"zlm.ini", "config.ini"} {
		file := filepath.Join(dir, name)
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		return string(data), err
	}
	return "", nil
}

// runtimeINI 按行复制媒体设置，丢弃旧回调和管理凭据，避免向旧服务发送事件。复杂度 O(配置长度)。
func runtimeINI(source string, node *sms.MediaServer, secret string) string {
	var out strings.Builder
	section := ""
	rtc := false
	for line := range strings.SplitSeq(source, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			section = strings.ToLower(trimmed)
		}
		key, _, _ := strings.Cut(trimmed, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if section == "[hook]" || section == "[api]" && key == "secret" || section == "[http]" && key == "port" {
			continue
		}
		if section == "[rtc]" && key == "port" {
			rtc = true
		}
		out.WriteString(line + "\n")
	}
	fmt.Fprintf(&out, "[api]\nsecret=%s\n[http]\nport=%d\n[hook]\nenable=0\n", secret, node.Ports.HTTP)
	if !rtc {
		first, _, _ := strings.Cut(node.RTPPortRange, "-")
		if port, err := strconv.ParseUint(first, 10, 16); err == nil && port > 0 {
			fmt.Fprintf(&out, "[rtc]\nport=%d\ntcpPort=%d\n", port, port)
		}
	}
	return out.String()
}

// temporaryINI 将引擎写回和 Owl 配置分离，原生引擎优先沿用本机密钥。
func temporaryINI(dir string, node *sms.MediaServer, native bool) (string, func() error, error) {
	source, err := mediaINI(dir)
	if err != nil {
		return "", nil, err
	}
	secret := uuid.NewString()
	if native {
		section := ""
		for line := range strings.SplitSeq(source, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				section = line
			}
			key, value, ok := strings.Cut(line, "=")
			if section == "[api]" && ok && strings.TrimSpace(key) == "secret" && strings.TrimSpace(value) != "" {
				secret = strings.TrimSpace(value)
			}
		}
		node.Secret = secret
	}
	temp, err := os.MkdirTemp("", "owl-media-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() error { return os.RemoveAll(temp) }
	path := filepath.Join(temp, "zlm.ini")
	if err := os.WriteFile(path, []byte(runtimeINI(source, node, secret)), 0600); err != nil {
		return "", nil, errors.Join(err, cleanup())
	}
	return path, cleanup, nil
}

// embeddedOptions 从 Owl 工作目录定位媒体资源和可选证书，避免使用临时配置目录。
func embeddedOptions(path string) (embedded.Options, error) {
	dir, err := os.Getwd()
	if err != nil {
		return embedded.Options{}, fmt.Errorf("获取 Go-ZLM 工作目录失败: %w", err)
	}
	opts := embedded.Options{ConfigPath: path, AssetDir: dir}
	cert := filepath.Join(dir, "default.pem")
	if _, err := os.Stat(cert); err == nil {
		opts.SSLPath = cert
	} else if !errors.Is(err, os.ErrNotExist) {
		return embedded.Options{}, fmt.Errorf("检查 Go-ZLM 证书失败: %w", err)
	}
	return opts, nil
}

// launchEmbedded 仅向驱动发布私有管理地址，运行结束后清理临时配置和密钥。
func launchEmbedded(ctx, op context.Context, dir string, n *sms.NodeManager, node *sms.MediaServer) (func() error, error) {
	path, cleanup, err := temporaryINI(dir, node, false)
	if err != nil {
		return nil, err
	}
	opts, err := embeddedOptions(path)
	if err != nil {
		return nil, errors.Join(err, cleanup())
	}
	server, err := startGoZLM(ctx, op, opts)
	if err != nil {
		return nil, errors.Join(err, cleanup())
	}
	if err := n.SetEmbeddedManagement(server.APIAddr, server.Secret); err != nil {
		return nil, errors.Join(err, server.Close(), cleanup())
	}
	node.Ports.HTTP = server.MediaHTTPPort
	return func() error { return errors.Join(server.Close(), n.SetEmbeddedManagement("", ""), cleanup()) }, nil
}

// launchNative 启动前确认本机端口空闲，失败必须等待进程退出后才能恢复旧引擎。
func launchNative(parent context.Context, path, dir string, start func(context.Context, string) (<-chan error, error), node *sms.MediaServer) (func() error, error) {
	address := net.JoinHostPort(node.IP, strconv.Itoa(node.Ports.HTTP))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	if err := listener.Close(); err != nil {
		return nil, err
	}
	config, cleanup, err := temporaryINI(dir, node, true)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	var done <-chan error
	if start != nil {
		done, err = start(ctx, config)
	} else {
		done, err = startProcess(ctx, path, config)
	}
	if err != nil {
		cancel()
		return nil, errors.Join(err, cleanup())
	}
	stop := func() error { cancel(); <-done; return cleanup() }
	if err := waitNative(ctx, done, address); err != nil {
		return nil, errors.Join(err, stop())
	}
	return stop, nil
}

// startProcess 只有 Wait 完成后才关闭通道，确保系统已经收回监听。
func startProcess(ctx context.Context, path, config string) (<-chan error, error) {
	cmd := bgproc.CommandContext(ctx, path, "-s", "default.pem", "-c", config)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { defer close(done); done <- cmd.Wait() }()
	return done, nil
}

// waitNative 给原生服务预留启动时间，后续由驱动验证管理接口和回调。
func waitNative(ctx context.Context, done <-chan error, address string) error {
	const startupTimeout = 8 * time.Second
	const interval = 100 * time.Millisecond
	timer := time.NewTimer(startupTimeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return errors.New("MediaServer 启动时退出")
		case <-timer.C:
			return errors.New("MediaServer 启动超时")
		case <-time.After(interval):
			if conn, err := net.DialTimeout("tcp", address, interval); err == nil {
				return conn.Close()
			}
		}
	}
}
