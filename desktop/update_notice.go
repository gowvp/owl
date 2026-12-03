//go:build desktop

package desktop

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
)

//go:embed frontend/update-notice.js
var updateNoticeScript string

//go:embed frontend/update-dialog.js
var updateDialogScript string

//go:embed frontend/update-dialog.css
var updateDialogCSS string

const updateNoticeRoute = "/__owl_desktop/update-notice"

type updateNoticeState struct {
	Phase   string `json:"phase"`
	Current string `json:"current"`
	Version string `json:"version"`
	Size    int64  `json:"size"`
	Percent int    `json:"percent"`
	Error   string `json:"error,omitempty"`
}

// UpdateNotice is a presentation and approval bridge for the trusted local
// desktop WebView, including the login screen. Ordinary browsers continue to
// use the separate authenticated admin upgrade API.
type UpdateNotice struct {
	ctx           context.Context
	origin, token string
	prepare       func(context.Context, string, func(int64, int64)) (func(), error)
	mu            sync.Mutex
	state         updateNoticeState
}

func NewUpdateNotice(ctx context.Context, port int, current string, prepare func(context.Context, string, func(int64, int64)) (func(), error)) (*UpdateNotice, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return &UpdateNotice{
		ctx: ctx, origin: fmt.Sprintf("http://127.0.0.1:%d", port), token: hex.EncodeToString(secret),
		prepare: prepare, state: updateNoticeState{Current: current},
	}, nil
}

// Offer records the version discovered by the normal desktop update watcher.
// Never replace a confirmation, progress indication or rollback in flight.
func (n *UpdateNotice) Offer(update DesktopUpdate) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state.Version == update.Version || (n.state.Phase != "" && n.state.Phase != "available" && n.state.Phase != "failed") {
		return
	}
	n.state = updateNoticeState{Phase: "available", Current: n.state.Current, Version: update.Version, Size: update.Size}
}

func (n *UpdateNotice) Rollback() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.state = updateNoticeState{Phase: "rollback", Current: n.state.Current}
}

func (n *UpdateNotice) snapshot() updateNoticeState {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.state
}

func (n *UpdateNotice) dismiss(version string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state.Version != version || (n.state.Phase != "available" && n.state.Phase != "failed" && n.state.Phase != "rollback") {
		return false
	}
	n.state.Phase, n.state.Error = "", ""
	return true
}

func (n *UpdateNotice) approve(version string) bool {
	n.mu.Lock()
	if n.ctx.Err() != nil || n.prepare == nil || version == "" || n.state.Version != version ||
		(n.state.Phase != "available" && n.state.Phase != "failed") {
		n.mu.Unlock()
		return false
	}
	n.state.Phase, n.state.Error, n.state.Percent = "downloading", "", 0
	n.mu.Unlock()
	// Independent of the individual WebView request: reload or navigation
	// must not cancel an explicitly approved installation.
	go func() {
		restart, err := n.prepare(n.ctx, version, func(current, total int64) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if total > 0 && current >= 0 {
				n.state.Percent = int(min(current, total) * 100 / total)
				if current >= total {
					n.state.Phase = "preparing"
				}
			}
		})
		n.mu.Lock()
		if err != nil || restart == nil {
			if err == nil {
				err = fmt.Errorf("升级未完成")
			}
			n.state.Phase, n.state.Error = "failed", err.Error()
			n.mu.Unlock()
			return
		}
		n.state.Phase, n.state.Percent = "restarting", 100
		n.mu.Unlock()
		restart()
	}()
	return true
}

func (n *UpdateNotice) JavaScript() string {
	origin, _ := json.Marshal(n.origin)
	token, _ := json.Marshal(n.token)
	css, _ := json.Marshal(updateDialogCSS)
	return fmt.Sprintf(`(() => {
  if (window.top !== window || location.origin !== %s || window.__owlDesktopUpdateNotice) return;
  Object.defineProperty(window,"__owlDesktopUpdateNotice",{value:true});
  const secret = %s;
  const route = %q;
  const dialogCSS = %s;
  %s
  %s
})();`, origin, token, updateNoticeRoute, css, updateDialogScript, updateNoticeScript)
}

func (n *UpdateNotice) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != updateNoticeRoute {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		send := func(code int, value any) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(value)
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		origin, _ := url.Parse(n.origin)
		if err != nil || !net.ParseIP(host).IsLoopback() || r.Host != origin.Host ||
			r.Method != http.MethodPost || r.Header.Get("Origin") != n.origin ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Owl-Desktop-Update-Token")), []byte(n.token)) != 1 {
			send(http.StatusForbidden, map[string]string{"error": "仅桌面端可访问"})
			return
		}
		var in struct {
			Action  string `json:"action"`
			Version string `json:"version"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&in); err != nil || decoder.Decode(new(any)) != io.EOF {
			send(http.StatusBadRequest, map[string]string{"error": "请求无效"})
			return
		}
		switch in.Action {
		case "status":
		case "approve":
			if !n.approve(in.Version) {
				send(http.StatusConflict, map[string]string{"error": "更新状态已变化，请重新确认"})
				return
			}
		case "dismiss":
			if !n.dismiss(in.Version) {
				send(http.StatusConflict, map[string]string{"error": "更新状态已变化"})
				return
			}
		default:
			send(http.StatusBadRequest, map[string]string{"error": "不支持的操作"})
			return
		}
		send(http.StatusOK, n.snapshot())
	})
}
