//go:build desktop

package desktop

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Connection is a desktop-client preference, not a server configuration field.
type Connection struct {
	Mode    string `json:"mode"`
	Address string `json:"address"`
}

func DefaultConnection() Connection { return Connection{Mode: "local"} }

// NormalizeConnection accepts a server base URL or its /web/ entry point.
// Remote content is loaded directly by the WebView, never by a privileged proxy.
func NormalizeConnection(in Connection) (Connection, error) {
	if in.Mode != "local" && in.Mode != "remote" {
		return Connection{}, errors.New("请选择本机服务或远程服务")
	}
	raw := strings.TrimSpace(in.Address)
	if raw == "" {
		if in.Mode == "local" {
			return Connection{Mode: "local"}, nil
		}
		return Connection{}, errors.New("请输入服务端地址")
	}
	if strings.ContainsAny(raw, "\r\n\t \\") {
		return Connection{}, errors.New("服务端地址格式不正确")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") || u.Opaque != "" {
		return Connection{}, errors.New("请输入有效的 HTTP 或 HTTPS 服务端地址（不含账号、参数或片段）")
	}
	if port := u.Port(); port != "" {
		p, e := strconv.Atoi(port)
		if e != nil || p < 1 || p > 65535 {
			return Connection{}, errors.New("服务端端口无效")
		}
	}
	if strings.HasSuffix(u.Host, ":") || ((strings.Contains(u.Hostname(), ":") || strings.HasPrefix(u.Host, "[")) && (net.ParseIP(u.Hostname()) == nil || !strings.HasPrefix(u.Host, "["))) {
		return Connection{}, errors.New("服务端端口无效")
	}
	switch u.EscapedPath() {
	case "", "/", "/web", "/web/", "/web/index.html":
	default:
		return Connection{}, errors.New("请输入 Owl 服务端根地址，例如 https://owl.example.com 或 http://192.168.1.10:15123")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && !(u.Scheme == "http" && port == "80") && !(u.Scheme == "https" && port == "443") {
		host += ":" + port
	}
	u.Host = host
	u.Path = ""
	u.RawPath = ""
	return Connection{Mode: in.Mode, Address: u.String()}, nil
}

func (c Connection) WebURL() string { return c.Address + "/web/" }

func (l Layout) connectionPath() string { return filepath.Join(l.Data, "configs", "desktop.json") }

func (l Layout) LoadConnection() (Connection, error) {
	data, err := os.ReadFile(l.connectionPath())
	if os.IsNotExist(err) {
		return DefaultConnection(), nil
	}
	if err != nil {
		return DefaultConnection(), err
	}
	var c Connection
	if err := json.Unmarshal(data, &c); err != nil {
		return DefaultConnection(), err
	}
	c, err = NormalizeConnection(c)
	if err != nil {
		return DefaultConnection(), err
	}
	return c, nil
}

func (l Layout) SaveConnection(c Connection) error {
	c, err := NormalizeConnection(c)
	if err != nil {
		return err
	}
	path := l.connectionPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".desktop-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	err = enc.Encode(c)
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

//go:embed frontend/connection.html
var connectionHTML []byte

//go:embed frontend/connection.js
var connectionJS []byte

//go:embed frontend/connection.css
var connectionCSS []byte

// ConnectionSettings serves only the desktop-owned settings window. The
// separate loopback origin and private capability are never injected into
// a local or remote Owl web page.
type ConnectionSettings struct {
	listener      net.Listener
	server        *http.Server
	origin, token string
	current       Connection
	startupError  string
	save          func(Connection) error
}

func NewConnectionSettings(current Connection, startupError string, save func(Connection) error) (*ConnectionSettings, error) {
	lis, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err = rand.Read(secret); err != nil {
		lis.Close()
		return nil, err
	}
	s := &ConnectionSettings{listener: lis, origin: "http://" + lis.Addr().String(), token: hex.EncodeToString(secret), current: current, startupError: startupError, save: save}
	s.server = &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	go func() { _ = s.server.Serve(lis) }()
	return s, nil
}

func (s *ConnectionSettings) URL() string { return s.origin + "/#" + s.token }
func (s *ConnectionSettings) Close()      { _ = s.server.Close() }

func (s *ConnectionSettings) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != s.listener.Addr().String() {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(connectionHTML)
			return
		case "/connection.js":
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			_, _ = w.Write(connectionJS)
			return
		case "/connection.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write(connectionCSS)
			return
		}
	}
	if r.URL.Path != "/api/connection" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Owl-Settings-Token")), []byte(s.token)) != 1 ||
		(r.Method == http.MethodPost && r.Header.Get("Origin") != s.origin) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	sendErr := func(status int, err error) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	}
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(struct {
			Connection
			StartupError string `json:"startup_error"`
		}{s.current, s.startupError})
	case http.MethodPost:
		var c Connection
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil || decoder.Decode(new(any)) != io.EOF {
			sendErr(http.StatusBadRequest, errors.New("设置内容无效"))
			return
		}
		c, err := NormalizeConnection(c)
		if err != nil {
			sendErr(http.StatusBadRequest, err)
			return
		}
		if err = s.save(c); err != nil {
			sendErr(http.StatusConflict, err)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	default:
		sendErr(http.StatusMethodNotAllowed, fmt.Errorf("unsupported method"))
	}
}

//go:embed frontend/login-connection.js
var loginConnectionJS string

// LoginScript handles the desktop login form on the configured origin only.
// This message is independent of the secret in the settings window URL.
func LoginScript(webURL string, remote, pending bool, message string) string {
	u, err := url.Parse(webURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return fmt.Sprintf(`(() => {
 if (window.top !== window || location.origin !== %q) return;
 const isRemote=%t, pending=%t, openMessage=%q;
 %s
})();`, u.Scheme+"://"+u.Host, remote, pending, message, loginConnectionJS)
}
