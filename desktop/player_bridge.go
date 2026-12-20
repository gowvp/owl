package desktop

import (
	"bufio"
	"context"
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
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/desktop/player"
)

//go:embed frontend/native-player.js
var nativePlayerAdapter string

//go:embed frontend/ptz.js
var nativePTZAdapter string

//go:embed frontend/ptz.css
var nativePTZCSS string

//go:embed frontend/macos-titlebar.css
var macTitleBarCSS string

const playerRoute = "/__owl_desktop/player"
const maxPlayers = 8

type playerSession struct {
	pipe      io.WriteCloser
	cmd       *exec.Cmd
	done      chan struct{}
	controlMu sync.Mutex
	frameMu   sync.Mutex
	latest    []byte
	seq       uint64
	notify    chan struct{}
}

func (s *playerSession) stop() {
	_ = s.pipe.Close()
	select {
	case <-s.done:
	case <-time.After(4 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}

func (s *playerSession) control(c player.Control) error {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	return json.NewEncoder(s.pipe).Encode(c)
}

func (s *playerSession) publish(frame []byte) {
	s.frameMu.Lock()
	s.latest = append(s.latest[:0], frame...)
	s.seq++
	close(s.notify)
	s.notify = make(chan struct{})
	s.frameMu.Unlock()
}

// Stream only the most recent frame: slow WebViews may drop frames, but never
// accumulate an unbounded queue or block the native decoder.
func (s *playerSession) stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	if err := rc.Flush(); err != nil {
		return
	}
	var seq uint64
	var frame []byte
	for {
		s.frameMu.Lock()
		n := s.seq
		notify := s.notify
		if n != seq {
			frame = append(frame[:0], s.latest...)
			seq = n
		}
		s.frameMu.Unlock()
		if len(frame) > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := w.Write(frame); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			frame = frame[:0]
			_ = rc.SetWriteDeadline(time.Time{})
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-notify:
		}
	}
}

// PlayerBridge is private to the Wails window. A random capability is injected
// into that WebView, not exposed in the public Owl HTTP API or static assets.
type PlayerBridge struct {
	token, origin, dir string
	endpoint           string
	remote             bool
	server             *http.Server
	mediaPorts         map[string]string
	mu                 sync.Mutex
	active             map[string]*playerSession
	lastError          map[string]string
	closed             bool
}

// NewPlayerBridge 读取本地端口覆盖，外部引擎没有本地 INI 时保留默认值。
func NewPlayerBridge(l Layout, httpPort int) (*PlayerBridge, error) {
	b := &PlayerBridge{origin: fmt.Sprintf("http://127.0.0.1:%d", httpPort), dir: filepath.Join(l.Assets, "player"),
		mediaPorts: map[string]string{"rtsp": "18554", "rtmp": "1935"}, active: make(map[string]*playerSession), lastError: make(map[string]string)}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	b.token = hex.EncodeToString(secret)
	// Preserve configured ZLM port overrides rather than hardcoding URLs.
	f, err := os.Open(filepath.Join(l.Data, "configs", "zlm.ini"))
	if os.IsNotExist(err) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	section := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if _, ok := b.mediaPorts[section]; !ok {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == "port" {
			b.mediaPorts[section] = strings.TrimSpace(val)
		}
	}
	return b, scanner.Err()
}
func titleBarJavaScript(macTitleBarHeight int) string {
	titleBar := ""
	if macTitleBarHeight > 0 {
		css, _ := json.Marshal(macTitleBarCSS)
		titleBar = fmt.Sprintf(`const mountTitleBar = () => {
  document.documentElement.style.setProperty("--owl-macos-titlebar-height", "%dpx");
  const titleBarStyle = document.createElement("style");
  titleBarStyle.id = "owl-macos-titlebar";
  titleBarStyle.textContent = %s;
  (document.head || document.documentElement).appendChild(titleBarStyle);
  };
  if (document.documentElement) mountTitleBar();
  else document.addEventListener("DOMContentLoaded", mountTitleBar, {once:true});`, macTitleBarHeight, css)
	}
	return titleBar
}

// RemoteTitleBarJavaScript contains only presentation CSS, never a native
// player capability or a settings endpoint.
func RemoteTitleBarJavaScript(origin string, height int) string {
	if height <= 0 {
		return ""
	}
	encoded, _ := json.Marshal(origin)
	return fmt.Sprintf(`(() => {
 if(window.top!==window || location.origin!==%s)return;
 %s
 })();`, encoded, titleBarJavaScript(height))
}

func (b *PlayerBridge) JavaScript(macTitleBarHeight int) string {
	origin, _ := json.Marshal(b.origin)
	token, _ := json.Marshal(b.token)
	ptzCSS, _ := json.Marshal(nativePTZCSS)
	titleBar := titleBarJavaScript(macTitleBarHeight)
	endpoint := playerRoute
	if b.endpoint != "" {
		endpoint = b.endpoint + playerRoute
	}
	return fmt.Sprintf(`(() => {
  if (window.top !== window || location.origin !== %s || window.owlNativePlayer) return;
  const secret = %s;
  const request = (body, signal) => fetch("%s", {method:"POST", headers:{"Content-Type":"application/json","X-Owl-Desktop-Token":secret}, body:JSON.stringify(body), signal});
  const call = async (body, signal) => {
    const res = await request(body, signal);
    if (!res.ok) {const result = await res.json().catch(()=>({})); throw new Error(result.error || "Native player unavailable");}
    return res.json();
  };
  Object.defineProperty(window,"owlNativePlayer",{value:Object.freeze({
    play: (id,url,signal,width) => call({action:"play",id,url,width},signal),
    frames: async (id,signal) => {
      const res=await request({action:"frames",id},signal);
      if(!res.ok||!res.body)throw new Error("无法连接原生画面");
      return res.body;
    },
    control: (id,control,value) => call(control==="volume"?{action:"control",id,control,volume:value}:{action:"control",id,control,value}),
    stop: id => call({action:"stop",id}),
    status: id => call({action:"status",id}),
  }), configurable:false});
  %s
  %s
  const ptzCSS = %s;
  %s
})();`, origin, token, endpoint, titleBar, nativePlayerAdapter, ptzCSS, nativePTZAdapter)
}

var playerID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type bridgeRequest struct {
	Action, ID, URL, Control string
	Width                    int
	Volume                   int
	Value                    bool
}

func (b *PlayerBridge) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != playerRoute {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		send := func(code int, body map[string]any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(body) }
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		expected := b.origin
		if b.endpoint != "" {
			expected = b.endpoint
		}
		origin, originErr := url.Parse(expected)
		if b.remote && r.Header.Get("Origin") == b.origin && r.Host == origin.Host {
			w.Header().Set("Access-Control-Allow-Origin", b.origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Owl-Desktop-Token")
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
			if r.Method == http.MethodOptions {
				w.WriteHeader(204)
				return
			}
		}
		if err != nil || originErr != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() ||
			r.Host != origin.Host || r.Header.Get("Origin") != b.origin || r.Method != http.MethodPost ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Owl-Desktop-Token")), []byte(b.token)) != 1 {
			send(http.StatusForbidden, map[string]any{"error": "native player is available only in Owl desktop"})
			return
		}
		var in bridgeRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&in); err != nil || !playerID.MatchString(in.ID) {
			send(http.StatusBadRequest, map[string]any{"error": "invalid player request"})
			return
		}
		switch in.Action {
		case "play":
			protocol, err := b.validateURL(in.URL)
			if err != nil {
				send(http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			width, height := player.FrameSize(in.Width, 0)
			if err := b.start(r.Context(), in.ID, player.Request{URL: in.URL, Protocol: protocol, Width: width, Height: height}); err != nil {
				send(http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
				return
			}
			send(http.StatusOK, map[string]any{"playing": true, "width": width, "height": height})
		case "frames", "control":
			b.mu.Lock()
			session := b.active[in.ID]
			b.mu.Unlock()
			if session == nil {
				send(http.StatusNotFound, map[string]any{"error": "native player is not running"})
				return
			}
			if in.Action == "frames" {
				session.stream(w, r)
				return
			}
			if in.Control != "pause" && in.Control != "mute" && in.Control != "volume" || in.Volume < 0 || in.Volume > 100 {
				send(http.StatusBadRequest, map[string]any{"error": "unsupported native playback control"})
				return
			}
			if err := session.control(player.Control{Action: in.Control, Value: in.Value, Volume: in.Volume}); err != nil {
				send(http.StatusServiceUnavailable, map[string]any{"error": "native player control unavailable"})
				return
			}
			send(http.StatusOK, map[string]any{"playing": true})
		case "stop":
			b.stop(in.ID)
			send(http.StatusOK, map[string]any{"playing": false})
		case "status":
			playing, msg := b.status(in.ID)
			send(http.StatusOK, map[string]any{"playing": playing, "error": msg})
		default:
			send(http.StatusBadRequest, map[string]any{"error": "unsupported player action"})
		}
	})
}

// Only URLs returned by Owl's local media routes are permitted; this bridge
// does not expose general-purpose execution, arbitrary file or remote URL access.
func (b *PlayerBridge) validateURL(raw string) (string, error) {
	if len(raw) > 7000 || strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("invalid playback URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || (u.Hostname() != "127.0.0.1" && !b.remote) || u.Path == "" || path.Clean(u.Path) != u.Path {
		return "", fmt.Errorf("only local Owl media URLs are supported")
	}
	if b.remote {
		target, _ := url.Parse(b.origin)
		if u.Hostname() != target.Hostname() {
			return "", fmt.Errorf("media host must match configured Owl server")
		}
		switch u.Scheme {
		case "http", "https", "ws", "wss":
			if u.Host != target.Host || !strings.HasPrefix(u.Path, "/proxy/sms/") || u.Query().Get("token") == "" {
				break
			}
			if strings.HasSuffix(u.Path, ".flv") {
				if u.Scheme == "ws" || u.Scheme == "wss" {
					return "WS-FLV", nil
				}
				return "FLV", nil
			}
			if strings.HasSuffix(u.Path, ".m3u8") && (u.Scheme == "http" || u.Scheme == "https") {
				return "HLS", nil
			}
		case "rtsp", "rtmp":
			if len(strings.Split(strings.TrimPrefix(u.Path, "/"), "/")) == 2 {
				return strings.ToUpper(u.Scheme), nil
			}
		}
		return "", fmt.Errorf("unsupported remote media URL")
	}
	switch u.Scheme {
	case "ws":
		if "http://"+u.Host == b.origin && strings.HasPrefix(u.Path, "/proxy/sms/") &&
			strings.HasSuffix(u.Path, ".flv") && u.Query().Get("token") != "" {
			return "WS-FLV", nil
		}
	case "http":
		if "http://"+u.Host == b.origin && strings.HasPrefix(u.Path, "/proxy/sms/") && u.Query().Get("token") != "" {
			switch {
			case strings.HasSuffix(u.Path, ".flv"):
				return "FLV", nil
			case strings.HasSuffix(u.Path, ".m3u8"):
				return "HLS", nil
			}
		}
	case "rtsp", "rtmp":
		p, e := strconv.Atoi(b.mediaPorts[u.Scheme])
		if e == nil && p > 0 && p <= 65535 && u.Port() == strconv.Itoa(p) && len(strings.Split(strings.TrimPrefix(u.Path, "/"), "/")) == 2 {
			return strings.ToUpper(u.Scheme), nil
		}
	}
	return "", fmt.Errorf("unsupported protocol or media port")
}

func (b *PlayerBridge) status(id string) (bool, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, active := b.active[id]
	msg := b.lastError[id]
	delete(b.lastError, id)
	return active, msg
}
func (b *PlayerBridge) stop(id string) {
	b.mu.Lock()
	s := b.active[id]
	delete(b.active, id)
	delete(b.lastError, id)
	b.mu.Unlock()
	if s != nil {
		s.stop()
	}
}
func (b *PlayerBridge) Close() {
	if b.server != nil {
		_ = b.server.Close()
	}
	b.mu.Lock()
	b.closed = true
	sessions := b.active
	b.active = make(map[string]*playerSession)
	b.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(s *playerSession) { defer wg.Done(); s.stop() }(s)
	}
	wg.Wait()
}
func (b *PlayerBridge) start(ctx context.Context, id string, req player.Request) error {
	req.Width, req.Height = player.FrameSize(req.Width, req.Height)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Serialize start/replacement for each slot, and publish a session before
	// waiting for startup so closing the drawer can interrupt initialization.
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return errors.New("desktop player is shutting down")
	}
	if b.active[id] == nil && len(b.active) >= maxPlayers {
		b.mu.Unlock()
		return errors.New("native player limit reached")
	}
	previous := b.active[id]
	delete(b.lastError, id)
	cmd := exec.Command(exe, "--mpv-player", b.dir)
	hideConsole(cmd)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		b.mu.Unlock()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = pipe.Close()
		b.mu.Unlock()
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = pipe.Close()
		b.mu.Unlock()
		return fmt.Errorf("start native player: %w", err)
	}
	s := &playerSession{pipe: pipe, cmd: cmd, done: make(chan struct{}), notify: make(chan struct{})}
	b.active[id] = s
	b.mu.Unlock()
	if previous != nil {
		go previous.stop()
	}
	ready := make(chan player.Response, 1)
	go func() {
		var response player.Response
		reader := bufio.NewReader(stdout)
		if line, err := reader.ReadBytes('\n'); err == nil {
			if err = json.Unmarshal(line, &response); err != nil {
				response.Error = "invalid native player response"
			}
		} else {
			response.Error = "native player exited before initialization"
		}
		if response.Ready && (response.Width != req.Width || response.Height != req.Height) {
			response = player.Response{Error: "invalid native frame dimensions"}
		}
		ready <- response
		var final player.Response
		if response.Ready {
			frame := make([]byte, req.Width*req.Height*4)
			for {
				ok, err := player.ReadFrame(reader, frame)
				if err != nil {
					if !errors.Is(err, io.EOF) {
						final.Error = "native frame stream interrupted"
					}
					break
				}
				if !ok {
					if line, err := reader.ReadBytes('\n'); err == nil {
						_ = json.Unmarshal(line, &final)
					}
					break
				}
				s.publish(frame)
			}
		}
		_, _ = io.Copy(io.Discard, reader)
		_ = cmd.Wait()
		close(s.done)
		b.mu.Lock()
		if b.active[id] == s {
			delete(b.active, id)
			if final.Error != "" {
				if len(b.lastError) >= 64 {
					clear(b.lastError)
				}
				b.lastError[id] = final.Error
			}
		}
		b.mu.Unlock()
	}()
	s.controlMu.Lock()
	err = json.NewEncoder(pipe).Encode(req)
	s.controlMu.Unlock()
	if err != nil {
		s.stop()
		return errors.New("native player pipe closed")
	}
	select {
	case res := <-ready:
		if !res.Ready {
			s.stop()
			if res.Error == "" {
				res.Error = "native player startup failed"
			}
			return errors.New(res.Error)
		}
		return nil
	case <-ctx.Done():
		s.stop()
		return ctx.Err()
	case <-time.After(25 * time.Second):
		s.stop()
		return errors.New("native player startup timeout")
	}
}

// NewRemotePlayerBridge exposes only playback controls to the explicitly configured
// server origin. Upgrade and settings capabilities are never shared with it.
func NewRemotePlayerBridge(l Layout, origin string) (*PlayerBridge, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid server origin")
	}
	lis, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err = rand.Read(secret); err != nil {
		lis.Close()
		return nil, err
	}
	b := &PlayerBridge{origin: u.Scheme + "://" + u.Host, token: hex.EncodeToString(secret), dir: filepath.Join(l.Assets, "player"), remote: true, endpoint: "http://" + lis.Addr().String(), active: make(map[string]*playerSession), lastError: make(map[string]string)}
	b.server = &http.Server{Handler: b.Wrap(http.NotFoundHandler()), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = b.server.Serve(lis) }()
	return b, nil
}
