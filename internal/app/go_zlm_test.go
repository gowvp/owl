package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/mediaserver"
)

func TestGoZLMLifetimeOutlivesOperation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "go-zlm.ini")
	if err := os.WriteFile(path, []byte(`[general]
listen_ip=127.0.0.1
[http]
port=0
sslport=0
[rtsp]
port=0
sslport=0
[rtmp]
port=0
sslport=0
[rtc]
port=0
tcpPort=0
signalingPort=0
signalingSslPort=0
[rtp_proxy]
port=0
[shell]
port=0
[hook]
enable=0
`), 0600); err != nil {
		t.Fatal(err)
	}
	appCtx, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	opCtx, finishOperation := context.WithTimeout(t.Context(), 3*time.Second)
	defer finishOperation()
	server, err := startGoZLM(appCtx, opCtx, mediaserver.Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	finishOperation()

	client := http.Client{Timeout: time.Second}
	resp, err := client.Get("http://" + server.APIAddr + "/index/api/getServerConfig?secret=" + url.QueryEscape(server.Secret))
	if err != nil {
		t.Fatalf("Go-ZLM did not survive the end of the operation: %v", err)
	}
	var result struct {
		Code int              `json:"code"`
		Data []map[string]any `json:"data"`
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(&result)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil || result.Code != 0 || len(result.Data) != 1 {
		t.Fatalf("management API not ready: HTTP %d, code %d, decode error %v", resp.StatusCode, result.Code, decodeErr)
	}

	if got := result.Data[0]["rtc.maxRtpCacheSize"]; got != "512" {
		t.Fatalf("Go-ZLM 默认 WebRTC 重传缓存 = %v，期望 512", got)
	}

	shutdown()
	done := make(chan error, 1)
	go func() { done <- server.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Go-ZLM did not stop with Owl")
	}
	if conn, err := net.DialTimeout("tcp", server.APIAddr, time.Second); err == nil {
		conn.Close()
		t.Fatal("management listener stayed open after shutdown")
	}
}
