package player

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// startWSFLVRelay connects to the authenticated Owl WebSocket FLV endpoint
// and exposes its bytes to libmpv through a private, per-player loopback HTTP
// stream. It does not decode, remux or re-encode the video.
func startWSFLVRelay(source string, lost <-chan struct{}) (string, func(), error) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "ws" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil || u.Fragment != "" ||
		!strings.HasPrefix(u.Path, "/proxy/sms/") || !strings.HasSuffix(u.Path, ".flv") || path.Clean(u.Path) != u.Path || u.Query().Get("token") == "" {
		return "", nil, fmt.Errorf("invalid local WS-FLV address")
	}
	lis, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	nonce := make([]byte, 32)
	if _, err = rand.Read(nonce); err != nil {
		lis.Close()
		return "", nil, err
	}
	route := "/" + hex.EncodeToString(nonce) + ".flv"
	ctx, cancel := context.WithCancel(context.Background())
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	addr := lis.Addr().String()
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.Host != addr || r.URL.Path != route {
				http.NotFound(w, r)
				return
			}
			upstreamCtx, stop := context.WithCancel(r.Context())
			defer stop()
			detach := context.AfterFunc(ctx, stop)
			defer detach()
			conn, resp, err := dialer.DialContext(upstreamCtx, source, nil)
			if err != nil {
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				http.Error(w, "WS-FLV connection failed", http.StatusBadGateway)
				return
			}
			defer conn.Close()
			stopConn := context.AfterFunc(upstreamCtx, func() { _ = conn.Close() })
			defer stopConn()
			// NextReader streams message fragments instead of allocating an entire
			// frame. Bound a pathological message size while supporting live IDRs.
			conn.SetReadLimit(32 << 20)
			w.Header().Set("Content-Type", "video/x-flv")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			rc := http.NewResponseController(w)
			w.WriteHeader(http.StatusOK)
			if err := rc.Flush(); err != nil {
				return
			}
			buf := make([]byte, 64<<10)
			for {
				_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
				kind, reader, err := conn.NextReader()
				if err != nil {
					return
				}
				if kind != websocket.BinaryMessage {
					continue
				}
				_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if _, err := io.CopyBuffer(w, reader, buf); err != nil {
					return
				}
				if err := rc.Flush(); err != nil {
					return
				}
				_ = rc.SetWriteDeadline(time.Time{})
			}
		})}
	go func() { _ = server.Serve(lis) }()
	closeRelay := func() { cancel(); _ = server.Close() }
	go func() {
		select {
		case <-lost:
			closeRelay()
		case <-ctx.Done():
		}
	}()
	return "http://" + addr + route, closeRelay, nil
}
