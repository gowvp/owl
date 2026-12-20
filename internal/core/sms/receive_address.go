package sms

import (
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const publicIPURL = "https://api.bilibili.com/x/web-interface/zone"

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// ReceiveAddresses 是 Owl 服务端所见的地址候选，不保证设备可达。
type ReceiveAddresses struct {
	LAN    []string `json:"lan_ips"`
	Public string   `json:"public_ip,omitempty"`
}

// LANReceiveAddresses 只枚举启用网卡上的内网 IPv4；物理/桥接网卡排在点对点隧道前。
func LANReceiveAddresses() []string {
	ifaces, _ := net.Interfaces()
	var addresses []net.Addr
	for _, tunnel := range []bool{false, true} {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || (iface.Flags&net.FlagPointToPoint != 0) != tunnel {
				continue
			}
			addrs, err := iface.Addrs()
			if err == nil {
				addresses = append(addresses, addrs...)
			}
		}
	}
	return localReceiveIPv4s(addresses)
}

func localReceiveIPv4s(addresses []net.Addr) []string {
	out := []string{}
	seen := make(map[netip.Addr]struct{})
	for _, raw := range addresses {
		host, _, _ := strings.Cut(raw.String(), "/")
		ip, err := netip.ParseAddr(host)
		ip = ip.Unmap()
		if err != nil || !ip.Is4() || (!ip.IsPrivate() && !carrierNAT.Contains(ip)) {
			continue
		}
		if _, ok := seen[ip]; !ok {
			seen[ip] = struct{}{}
			out = append(out, ip.String())
		}
	}
	return out
}

// ValidReceiveAddress 接受不含端口和路径、可向设备公布的 IPv4 或 DNS 主机名。
func ValidReceiveAddress(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Is4() && ip.IsGlobalUnicast() && ip.As4()[0] != 0
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 || strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return false
	}
	hasNonDigit := false
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			switch {
			case r >= '0' && r <= '9':
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '-':
				hasNonDigit = true
			default:
				return false
			}
		}
	}
	return hasNonDigit
}

func DefaultReceiveAddress(configured string, lan []string, inContainer bool) string {
	configured = strings.TrimSpace(configured)
	if ValidReceiveAddress(configured) {
		return configured
	}
	// 容器网桥 IP 通常只能在宿主机内访问，不能作为设备的默认收流地址。
	if !inContainer && len(lan) > 0 {
		return lan[0]
	}
	return ""
}

var receiveAddressCache struct {
	sync.Mutex
	until time.Time
	ip    string
}

var publicIPClient = &http.Client{
	Timeout:       2 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
}

// SuggestedReceiveAddresses 只有打开下拉框时才查询公网 IP，缓存限制外部请求频率。
func SuggestedReceiveAddresses(ctx context.Context) ReceiveAddresses {
	out := ReceiveAddresses{LAN: LANReceiveAddresses(), Public: publicReceiveAddress(ctx)}
	for _, ip := range out.LAN {
		if ip == out.Public {
			out.Public = ""
			break
		}
	}
	return out
}

func publicReceiveAddress(ctx context.Context) string {
	receiveAddressCache.Lock()
	defer receiveAddressCache.Unlock()
	if time.Now().Before(receiveAddressCache.until) {
		return receiveAddressCache.ip
	}
	if ctx.Err() != nil {
		return ""
	}
	// 全局查询与当前浏览器连接解耦；调用方关页不影响其他等待者。
	ip := discoverPublicIPv4(context.WithoutCancel(ctx), publicIPClient, publicIPURL)
	ttl := 10 * time.Minute
	if ip == "" {
		ttl = 30 * time.Second
	}
	receiveAddressCache.ip, receiveAddressCache.until = ip, time.Now().Add(ttl)
	return ip
}

func discoverPublicIPv4(ctx context.Context, client *http.Client, url string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(body) > 4096 {
		return ""
	}
	var result struct {
		Code *int `json:"code"`
		Data struct {
			Addr string `json:"addr"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &result) != nil || result.Code == nil || *result.Code != 0 {
		return ""
	}
	ip, err := netip.ParseAddr(result.Data.Addr)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNAT.Contains(ip) || !ValidReceiveAddress(ip.String()) {
		return ""
	}
	return ip.String()
}
