package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/gowvp/go-zlmediakit/mediaserver"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/sms"
)

func mediaHost(ctx context.Context, bc *conf.Bootstrap) sms.EngineHost {
	return sms.EngineHost{Context: ctx, Launch: func(op context.Context, _ sms.EngineMode, n *sms.NodeManager, node *sms.MediaServer) (func() error, error) {
		return launchEmbedded(ctx, op, bc.ConfigDir, bc.SimulatorFFmpeg, n, node)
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
func runtimeINI(source string, node *sms.MediaServer, secret, helper string) string {
	var out strings.Builder
	section := ""
	rtc := false
	for line := range strings.SplitSeq(source, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			section = strings.ToLower(trimmed)
		}
		originalKey, value, _ := strings.Cut(trimmed, "=")
		key := strings.ToLower(strings.TrimSpace(originalKey))
		if section == "[hook]" || section == "[api]" && key == "secret" || section == "[http]" && key == "port" {
			continue
		}
		if section == "[rtc]" && key == "port" {
			rtc = true
		}
		if helper != "" {
			switch section + "." + key {
			case "[ffmpeg].bin":
				if path := strings.TrimSpace(value); path == "./"+filepath.Base(helper) || path == filepath.Base(helper) {
					line = "bin=" + filepath.ToSlash(helper)
				}
			case "[http].rootpath", "[protocol].hls_save_path", "[protocol].mp4_save_path", "[api].snaproot":
				// The old portable MediaServer resolved these stock paths from zlm/.
				// Embedded Go-ZLM resolves them from the Owl data directory instead.
				switch strings.TrimSpace(value) {
				case "../media":
					line = strings.TrimSpace(originalKey) + "=./media"
				case "../media/snap":
					line = strings.TrimSpace(originalKey) + "=./media/snap"
				}
			}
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

// temporaryINI 将引擎写回和 Owl 配置分离。
func temporaryINI(dir string, node *sms.MediaServer, helper string) (string, func() error, error) {
	source, err := mediaINI(dir)
	if err != nil {
		return "", nil, err
	}
	secret := uuid.NewString()
	temp, err := os.MkdirTemp("", "owl-media-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() error { return os.RemoveAll(temp) }
	path := filepath.Join(temp, "zlm.ini")
	if err := os.WriteFile(path, []byte(runtimeINI(source, node, secret, helper)), 0600); err != nil {
		return "", nil, errors.Join(err, cleanup())
	}
	return path, cleanup, nil
}

// embeddedOptions 从 Owl 工作目录定位媒体资源和可选证书，避免使用临时配置目录。
func embeddedOptions(path string) (mediaserver.Options, error) {
	dir, err := os.Getwd()
	if err != nil {
		return mediaserver.Options{}, fmt.Errorf("获取 Go-ZLM 工作目录失败: %w", err)
	}
	opts := mediaserver.Options{ConfigPath: path, AssetDir: dir}
	cert := filepath.Join(dir, "default.pem")
	if _, err := os.Stat(cert); err == nil {
		opts.SSLPath = cert
	} else if !errors.Is(err, os.ErrNotExist) {
		return mediaserver.Options{}, fmt.Errorf("检查 Go-ZLM 证书失败: %w", err)
	}
	return opts, nil
}

// launchEmbedded 仅向驱动发布私有管理地址，运行结束后清理临时配置和密钥。
func launchEmbedded(ctx, op context.Context, dir, helper string, n *sms.NodeManager, node *sms.MediaServer) (func() error, error) {
	path, cleanup, err := temporaryINI(dir, node, helper)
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
