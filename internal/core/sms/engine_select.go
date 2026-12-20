package sms

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/gowvp/owl/internal/conf"
)

// EngineMode 表示部署方式，不等同于媒体节点所用的 HTTP 协议。
type EngineMode string

const (
	EngineRemoteZLM EngineMode = "remote-zlm"
	EngineGoZLM     EngineMode = "go-zlm"
	EngineNativeZLM EngineMode = "native-zlm"
	EngineLal       EngineMode = "lal"
)

// ErrEngineUnavailable 说明所选目标尚未配置或未安装。
var ErrEngineUnavailable = errors.New("流媒体引擎不可用")

// EngineAvailability 只反映配置和安装状态，不把一次连接失败当成未配置。
type EngineAvailability struct {
	RemoteZLM bool
	GoZLM     bool
	NativeZLM bool
	Lal       bool
}

// ResolveMediaEngine 在首次启动决定默认引擎；显式选择不会被启动优先级覆盖。
func ResolveMediaEngine(preferred EngineMode, legacy conf.Media, available EngineAvailability) (EngineMode, error) {
	available.RemoteZLM = available.RemoteZLM || legacyRemoteZLM(legacy)
	if preferred != "" {
		if !available.has(preferred) {
			return "", fmt.Errorf("%w: %s", ErrEngineUnavailable, preferred)
		}
		return preferred, nil
	}
	if legacy.Type == ProtocolLalmax && available.Lal {
		return EngineLal, nil
	}
	for _, candidate := range []EngineMode{EngineRemoteZLM, EngineGoZLM, EngineNativeZLM, EngineLal} {
		if available.has(candidate) {
			return candidate, nil
		}
	}
	return "", ErrEngineUnavailable
}

// has 查询目标是否可以尝试启动或连接。
func (a EngineAvailability) has(mode EngineMode) bool {
	switch mode {
	case EngineRemoteZLM:
		return a.RemoteZLM
	case EngineGoZLM:
		return a.GoZLM
	case EngineNativeZLM:
		return a.NativeZLM
	case EngineLal:
		return a.Lal
	default:
		return false
	}
}

// legacyRemoteZLM 识别旧版非回环 ZLM 配置（包括 Docker 服务名）；裸回环可能是旧内置默认值。
func legacyRemoteZLM(legacy conf.Media) bool {
	if legacy.HTTPPort < 1 || legacy.HTTPPort > 65535 ||
		legacy.Type != "" && legacy.Type != ProtocolZLMediaKit {
		return false
	}
	host := strings.Trim(strings.TrimSpace(legacy.IP), "[]")
	if host == "" || strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.Unmap().IsLoopback() && !ip.IsUnspecified()
	}
	return !strings.ContainsAny(host, "/:@ ?#")
}
