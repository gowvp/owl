package desktop

import (
	"context"
	"github.com/gowvp/owl/desktop/player"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func bridgeFixture(t *testing.T) *PlayerBridge {
	t.Helper()
	l := testLayout(t)
	if _, err := l.Prepare(); err != nil {
		t.Fatal(err)
	}
	b, err := NewPlayerBridge(l, 15123)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}
func TestNativePlayerURL(t *testing.T) {
	b := bridgeFixture(t)
	for _, c := range []struct{ url, protocol string }{
		{"http://127.0.0.1:15123/proxy/sms/live/test.live.flv?token=sample", "FLV"},
		{"http://127.0.0.1:15123/proxy/sms/live/test/hls.fmp4.m3u8?token=sample", "HLS"},
		{"http://127.0.0.1:15123/proxy/sms/live/test/hls.fmp4.m3u8", ""},
		{"rtsp://127.0.0.1:18554/live/test", "RTSP"},
		{"rtmp://127.0.0.1:1935/live/test", "RTMP"},
		{"http://127.0.0.1:15123/proxy/sms/live/test.live.flv", ""},
		{"http://127.0.0.1:15123/health", ""},
		{"rtsp://127.0.0.1:554/live/test", ""},
		{"rtmp://192.0.2.10:1935/live/test", ""},
		{"file:///tmp/movie.mp4", ""},
		{"ws://127.0.0.1:15123/proxy/sms/live/test.live.flv?token=sample", "WS-FLV"},
		{"ws://127.0.0.1:15123/proxy/sms/live/test.live.flv", ""},
		{"ws://127.0.0.1:15124/proxy/sms/live/test.live.flv?token=sample", ""},
		{"ws://192.0.2.10:15123/proxy/sms/live/test.live.flv?token=sample", ""},
		{"ws://127.0.0.1:15123/proxy/sms/live/test.m3u8?token=sample", ""},
		{"ws://127.0.0.1:15123/other/test.flv?token=sample", ""},
	} {
		got, err := b.validateURL(c.url)
		if c.protocol == "" {
			if err == nil {
				t.Errorf("unexpected URL acceptance: %s", c.url)
			}
			continue
		}
		if err != nil || got != c.protocol {
			t.Errorf("%s: %s, %v", c.url, got, err)
		}
	}
}
func TestNativePlayerBridgeAuthorization(t *testing.T) {
	b := bridgeFixture(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h := b.Wrap(next)
	for _, c := range []struct {
		name, origin, token, remote, method string
		want                                int
	}{
		{"valid", b.origin, b.token, "127.0.0.1:1234", "POST", 200},
		{"bad token", b.origin, "wrong", "127.0.0.1:1234", "POST", 403},
		{"wrong origin", "https://example.com", b.token, "127.0.0.1:1234", "POST", 403},
		{"remote", b.origin, b.token, "192.0.2.10:1234", "POST", 403},
		{"get", b.origin, b.token, "127.0.0.1:1234", "GET", 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, b.origin+playerRoute, strings.NewReader(`{"action":"status","id":"test"}`))
			r.RemoteAddr = c.remote
			r.Header.Set("Origin", c.origin)
			r.Header.Set("X-Owl-Desktop-Token", c.token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Errorf("got %d want %d", w.Code, c.want)
			}
		})
	}
	r := httptest.NewRequest("GET", b.origin+"/health", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatal("ordinary API did not reach next handler")
	}
}

func TestNativePlayerSessionLifecycle(t *testing.T) {
	t.Setenv("OWL_TEST_NATIVE_PLAYER", "1")
	b := bridgeFixture(t)
	start := func(protocol, url string) *playerSession {
		t.Helper()
		if err := b.start(context.Background(), "camera", player.Request{URL: url, Protocol: protocol}); err != nil {
			t.Fatal(err)
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.active["camera"]
	}
	first := start("FLV", "http://127.0.0.1:15123/proxy/sms/live/test.live.flv?token=sample")
	if first == nil {
		t.Fatal("missing first player")
	}
	second := start("RTSP", "rtsp://127.0.0.1:18554/live/test")
	if second == nil || second == first {
		t.Fatal("protocol change did not replace player")
	}
	select {
	case <-first.done:
	case <-time.After(6 * time.Second):
		t.Fatal("previous player survived replacement")
	}
	b.stop("camera")
	select {
	case <-second.done:
	case <-time.After(6 * time.Second):
		t.Fatal("player survived close")
	}
	if active, _ := b.status("camera"); active {
		t.Fatal("player still listed after stop")
	}
	third := start("RTMP", "rtmp://127.0.0.1:1935/live/test")
	b.Close()
	select {
	case <-third.done:
	case <-time.After(6 * time.Second):
		t.Fatal("player survived Owl shutdown")
	}
}

func TestMacTitleBarInjection(t *testing.T) {
	b := bridgeFixture(t)
	normal := b.JavaScript(0)
	if strings.Contains(normal, "owl-macos-titlebar") {
		t.Fatal("macOS title bar styling leaked to another platform")
	}
	mac := b.JavaScript(28)
	for _, expected := range []string{
		`"--owl-macos-titlebar-height", "28px"`,
		`titleBarStyle.id = "owl-macos-titlebar"`,
		`[vaul-drawer-wrapper]`,
		`border-top: var(--owl-macos-titlebar-height) solid transparent`,
	} {
		if !strings.Contains(mac, expected) {
			t.Errorf("macOS WebView script is missing %q", expected)
		}
	}
	if strings.Index(mac, "location.origin !==") >= strings.Index(mac, "titleBarStyle.id") {
		t.Fatal("title bar styling must be behind the trusted WebView origin guard")
	}
}

func TestNativePlayerFrameStream(t *testing.T) {
	t.Setenv("OWL_TEST_NATIVE_PLAYER", "1")
	b := bridgeFixture(t)
	server := httptest.NewServer(b.Wrap(http.NotFoundHandler()))
	defer server.Close()
	b.origin = server.URL
	if err := b.start(context.Background(), "frame", player.Request{URL: server.URL + "/proxy/sms/live/test.live.flv?token=sample", Protocol: "FLV", Width: 320}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+playerRoute, strings.NewReader(`{"action":"frames","id":"frame"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", b.origin)
	req.Header.Set("X-Owl-Desktop-Token", b.token)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	frame := make([]byte, 320*180*4)
	if _, err := io.ReadFull(resp.Body, frame); err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = resp.Body.Close()
	b.stop("frame")
}

func TestRemoteNativePlayerScope(t *testing.T) {
	b, err := NewRemotePlayerBridge(Layout{Assets: t.TempDir()}, "https://owl.example")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"wss://owl.example/proxy/sms/live/test.flv?token=sample", true},
		{"https://owl.example/proxy/sms/live/test.m3u8?token=sample", true},
		{"rtsp://owl.example:554/live/test", true},
		{"rtmp://owl.example:1935/live/test", true},
		{"file:///etc/passwd", false},
		{"http://127.0.0.1/proxy/sms/live/test.flv?token=sample", false},
		{"https://owl.example/proxy/sms/live/test.flv", false},
	} {
		_, err := b.validateURL(tc.url)
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.url, err)
		}
	}
	r := httptest.NewRequest("POST", b.endpoint+playerRoute, strings.NewReader(`{"action":"status","id":"remote"}`))
	r.Header.Set("Origin", b.origin)
	r.Header.Set("X-Owl-Desktop-Token", b.token)
	r.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	b.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != b.origin {
		t.Fatal(w.Code, w.Header())
	}
	r.Header.Set("Origin", "https://other.example")
	w = httptest.NewRecorder()
	b.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("unconfigured origin accepted")
	}
}
