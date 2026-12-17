//go:build desktop

package desktop

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeConnection(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"192.168.1.50:15123", "http://192.168.1.50:15123"},
		{"https://OWL.example.com/web/index.html", "https://owl.example.com"},
		{"https://owl.example.com:443/web/", "https://owl.example.com"},
		{"http://[2001:db8::1]:15123/web", "http://[2001:db8::1]:15123"},
		{"http://localhost:80/", "http://localhost"},
	} {
		c, err := NormalizeConnection(Connection{Mode: "remote", Address: tc.raw})
		if err != nil || c.Address != tc.want || c.WebURL() != tc.want+"/web/" {
			t.Errorf("%q: got %+v, %v", tc.raw, c, err)
		}
	}
	for _, raw := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "ftp://host", "http://user:pass@host", "http://host:0", "https://host:65536", "http://host:", "http://host/path", "http://host/web/?foo=1", "http://host/#foo", "http://host\\evil", "http://::1", "http://[bad]"} {
		if c, err := NormalizeConnection(Connection{Mode: "remote", Address: raw}); err == nil {
			t.Errorf("accepted invalid address %q: %+v", raw, c)
		}
	}
	if c, err := NormalizeConnection(DefaultConnection()); err != nil || c.Mode != "local" {
		t.Fatal(c, err)
	}
	if _, err := NormalizeConnection(Connection{Mode: "unknown", Address: "https://example.com"}); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestConnectionPersistence(t *testing.T) {
	l := Layout{Data: t.TempDir(), Assets: "missing"}
	if c, err := l.LoadConnection(); err != nil || c != DefaultConnection() {
		t.Fatal(c, err)
	}
	next := Connection{Mode: "remote", Address: "https://owl.example.com/web/"}
	if err := l.SaveConnection(next); err != nil {
		t.Fatal(err)
	}
	c, err := l.LoadConnection()
	if err != nil || c.Mode != "remote" || c.Address != "https://owl.example.com" {
		t.Fatal(c, err)
	}
	// Remote preference does not require or create local service config/assets.
	if _, err := os.Stat(filepath.Join(l.Data, "configs", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("unexpected local config: %v", err)
	}
	if err := l.SaveConnection(Connection{Mode: "local", Address: c.Address}); err != nil {
		t.Fatal(err)
	}
	c, err = l.LoadConnection()
	if err != nil || c.Mode != "local" || c.Address != "https://owl.example.com" {
		t.Fatal(c, err)
	}
	if err := os.WriteFile(l.connectionPath(), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LoadConnection(); err == nil {
		t.Fatal("invalid preference should report an error")
	}
}

func TestConnectionSettingsPrivate(t *testing.T) {
	var got Connection
	calls := 0
	s, err := NewConnectionSettings(DefaultConnection(), "port unavailable", func(c Connection) error { calls++; got = c; return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		method, path, token, origin, body, host string
		status                                  int
	}{
		{"GET", "/", "", "", "", "", 200},
		{"GET", "/connection.js", "", "", "", "", 200},
		{"GET", "/api/connection", "", "", "", "", 403},
		{"GET", "/api/connection", s.token, "", "", "", 200},
		{"POST", "/api/connection", "", "https://owl.example.com", `{"mode":"remote","address":"https://server.example.com"}`, "", 403},
		{"POST", "/api/connection", s.token, "https://owl.example.com", `{"mode":"remote","address":"https://server.example.com"}`, "", 403},
		{"POST", "/api/connection", s.token, s.origin, `{"mode":"remote","address":"https://server.example.com"}`, "attacker.example", 403},
		{"POST", "/api/connection", s.token, s.origin, `{"mode":"remote","address":"file:///tmp/foo"}`, "", 400},
		{"POST", "/api/connection", s.token, s.origin, `{"mode":"remote","address":"https://server.example.com","arg":"unknown"}`, "", 400},
		{"POST", "/api/connection", s.token, s.origin, `{"mode":"remote","address":"https://server.example.com/web/"}`, "", 200},
	} {
		r := httptest.NewRequest(tc.method, s.origin+tc.path, strings.NewReader(tc.body))
		if tc.host != "" {
			r.Host = tc.host
		}
		r.Header.Set("X-Owl-Settings-Token", tc.token)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s: status=%d expected=%d body=%s", tc.method, tc.path, w.Code, tc.status, w.Body)
		}
		if tc.method == "GET" && tc.path == "/api/connection" && w.Code == 200 {
			var info struct {
				Connection
				StartupError string `json:"startup_error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || info.Mode != "local" || info.StartupError != "port unavailable" {
				t.Fatal(info, err)
			}
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("settings must not allow CORS")
		}
		if tc.path == "/" && strings.Contains(w.Body.String(), s.token) {
			t.Fatal("settings secret leaked in HTML")
		}
	}
	if calls != 1 || got.Mode != "remote" || got.Address != "https://server.example.com" {
		t.Fatal(calls, got)
	}
	// Verify the actual listener binds to IPv4 loopback only.
	resp, err := http.Get(s.origin + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 200 || !strings.HasPrefix(s.listener.Addr().String(), "127.0.0.1:") {
		t.Fatal(resp.StatusCode, s.listener.Addr())
	}
	if js := RemoteTitleBarJavaScript("https://server.example.com", 28); strings.Contains(js, "owlNativePlayer") || strings.Contains(js, "X-Owl") {
		t.Fatal("remote received privileged JavaScript")
	}
}

func TestLoginScript(t *testing.T) {
	if LoginScript("", false, false, "secret") != "" {
		t.Fatal("unexpected injection into startup error window")
	}
	for _, c := range []struct {
		url    string
		remote bool
	}{{"https://owl.example", true}, {"http://127.0.0.1:15123", false}} {
		js := LoginScript(c.url+"/web/", c.remote, true, "open-only")
		if !strings.Contains(js, "window.top !== window") || !strings.Contains(js, `location.origin !== "`+c.url+`"`) ||
			!strings.Contains(js, "open-only") || strings.Contains(js, "fetch(") || strings.Contains(js, "/api/connection") {
			t.Fatal("invalid settings entry")
		}
	}
}
