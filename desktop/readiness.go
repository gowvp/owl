package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/gowvp/owl/internal/conf"
)

// WaitMedia only reports readiness when the bundled ZLM's HTTP API accepts the
// configured secret. Keep retries bounded so missing dependencies/ports fail
// visibly instead of presenting a nonfunctional media UI.
func WaitMedia(ctx context.Context, bc *conf.Bootstrap) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	body, _ := json.Marshal(map[string]string{"secret": bc.Media.Secret})
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/index/api/getServerConfig", bc.Media.HTTPPort)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if resp, err := client.Do(req); err == nil {
			var result struct {
				Code int
				Data []json.RawMessage
			}
			ok := resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&result) == nil && result.Code == 0 && len(result.Data) > 0
			_ = resp.Body.Close()
			if ok {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("ZLM did not become ready on port %d (check logs/zlm)", bc.Media.HTTPPort)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// CheckWeb is used by native release smoke tests. Check both the desktop
// loopback URL and an available LAN address, without using HTTP proxy settings.
func CheckWeb(ctx context.Context, port int) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	hosts := []string{"127.0.0.1"}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				hosts = append(hosts, ip.String())
				break
			}
		}
	}
	for _, host := range hosts {
		base := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
		for _, path := range []string{"/health", "/", "/web/", "/__owl_desktop/update.js"} {
			for {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
				if err != nil {
					return err
				}
				if resp, err := client.Do(req); err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						break
					}
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("Owl HTTP smoke test failed: %s%s", base, path)
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		// A freshly installed server rejects protected endpoints with 409
		// until account initialization; initialized servers reject with 401/403.
		for _, endpoint := range []struct{ method, path string }{
			{http.MethodGet, "/app/desktop/version/check"},
			{http.MethodPost, "/app/upgrade"},
		} {
			reqUpdate, err := http.NewRequestWithContext(ctx, endpoint.method, base+endpoint.path, nil)
			if err != nil {
				return err
			}
			updateResp, err := client.Do(reqUpdate)
			if err != nil {
				return err
			}
			_ = updateResp.Body.Close()
			switch updateResp.StatusCode {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict:
			default:
				return fmt.Errorf("unauthenticated desktop upgrade unexpectedly accessible via %s%s: %d", base, endpoint.path, updateResp.StatusCode)
			}
		}
		// Ordinary browsers (even on localhost) cannot launch native players.
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+playerRoute, bytes.NewBufferString(`{"action":"status","id":"smoke"}`))
		if err != nil {
			return err
		}
		req.Header.Set("Origin", base)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			return fmt.Errorf("private desktop player unexpectedly accessible via %s: %d", base, resp.StatusCode)
		}
	}
	return nil
}
